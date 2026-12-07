package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/amlun/linda/internal/driverutil"
	"github.com/gomodule/redigo/redis"
)

const redisHealthCheckInterval = time.Minute

var errRedisNotConnected = backend.ErrNotConnected

// newRedisPool validates the configuration and checks the first connection before
// publishing the pool. Every connection has bounded network and TLS operations.
func newRedisPool(rawURL string, timeout time.Duration) (*redis.Pool, error) {
	if timeout <= 0 {
		return nil, errors.New("redis timeout must be positive")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid redis URL: %w", err)
	}
	if u.Scheme != "redis" && u.Scheme != "rediss" {
		return nil, errors.New("redis URL scheme must be redis or rediss")
	}
	if u.Opaque != "" || u.Fragment != "" {
		return nil, errors.New("redis URL must be hierarchical and have no fragment")
	}
	// Redigo ignores query parameters. Preserve validation of unrelated values
	// even though shared timeout parsing leaves driver-specific values alone.
	if _, err := url.ParseQuery(u.RawQuery); err != nil {
		return nil, fmt.Errorf("invalid connection query: %w", err)
	}
	if _, err := driverutil.ConnectionTimeout(u); err != nil {
		return nil, err
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("redis URL port must be between 1 and 65535")
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("redis URL port must not be empty")
	}
	if u.Path != "" && u.Path != "/" {
		database := strings.TrimPrefix(u.Path, "/")
		if _, err := strconv.ParseUint(database, 10, 0); err != nil {
			return nil, errors.New("redis URL database must be a nonnegative integer")
		}
	}

	pool := &redis.Pool{
		MaxIdle:     3,
		IdleTimeout: 180 * time.Second,
		DialContext: newRedisDialer(rawURL, timeout),
		TestOnBorrowContext: func(ctx context.Context, conn redis.Conn, lastUsed time.Time) error {
			if time.Since(lastUsed) < redisHealthCheckInterval {
				return nil
			}
			_, err := doRedisContext(conn, ctx, "PING")
			return err
		},
	}
	conn := pool.Get()
	_, err = conn.Do("PING")
	conn.Close()
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect redis: %w", err)
	}
	return pool, nil
}

func newRedisDialer(rawURL string, timeout time.Duration, options ...redis.DialOption) func(context.Context) (redis.Conn, error) {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 5 * time.Minute}
	return func(ctx context.Context) (redis.Conn, error) {
		var stop func() bool
		dialOptions := []redis.DialOption{
			redis.DialConnectTimeout(timeout),
			redis.DialReadTimeout(timeout),
			redis.DialWriteTimeout(timeout),
			redis.DialTLSHandshakeTimeout(timeout),
		}
		dialOptions = append(dialOptions, options...)
		dialOptions = append(dialOptions, redis.DialContextFunc(func(_ context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(redisIOContext{ctx}, network, address)
			if err != nil {
				return nil, err
			}
			// Redigo's TLS handshake does not observe ctx. Keep cancellation
			// attached to the raw socket through TLS, AUTH and SELECT setup.
			stop = context.AfterFunc(ctx, func() { conn.Close() })
			return conn, nil
		}))
		// Redigo's AUTH and SELECT commands need the same deadline adaptation
		// as TCP dialing and regular commands. Cancellation still observes ctx.
		conn, err := redis.DialURLContext(redisIOContext{ctx}, rawURL, dialOptions...)
		if stop != nil {
			stop()
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			if conn != nil {
				conn.Close()
			}
			return nil, ctxErr
		}
		return conn, err
	}
}

// Redigo and net.Dialer copy ctx.Deadline to socket deadlines, which can expire
// before ctx.Err is set and turn a caller deadline into a network timeout.
// Let Done cancel I/O instead; configured network timeouts still apply.
// Err and Value retain the caller's semantics, as does pool acquisition.
type redisIOContext struct{ context.Context }

func (redisIOContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func doRedisContext(conn redis.Conn, ctx context.Context, command string, args ...interface{}) (interface{}, error) {
	if ctx == nil {
		return nil, errors.New("redis context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return redis.DoContext(conn, redisIOContext{ctx}, command, args...)
}

func doRedisScript(ctx context.Context, conn redis.Conn, script *redis.Script, keysAndArgs ...interface{}) (interface{}, error) {
	if ctx == nil {
		return nil, errors.New("redis context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Hide the caller's deadline the same way commands do: cancellation still
	// arrives through Done, while the pool's network timeout stays in force.
	return script.DoContext(redisIOContext{ctx}, conn, keysAndArgs...)
}

func getRedisConnection(pool *redis.Pool) (redis.Conn, error) {
	return getRedisConnectionContext(context.Background(), pool)
}

func getRedisConnectionContext(ctx context.Context, pool *redis.Pool) (redis.Conn, error) {
	if ctx == nil {
		return nil, errors.New("redis context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pool == nil {
		return nil, errRedisNotConnected
	}
	conn, err := pool.GetContext(ctx)
	if err != nil {
		if conn != nil {
			conn.Close()
		}
		return nil, err
	}
	return conn, nil
}

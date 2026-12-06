package linda

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gomodule/redigo/redis"
)

const redisHealthCheckInterval = time.Minute

var errRedisNotConnected = errors.New("redis driver is not connected")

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
	if _, err := connectionTimeout(u); err != nil {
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
		Dial: func() (redis.Conn, error) {
			return redis.DialURL(rawURL,
				redis.DialConnectTimeout(timeout),
				redis.DialReadTimeout(timeout),
				redis.DialWriteTimeout(timeout),
				redis.DialTLSHandshakeTimeout(timeout),
			)
		},
		TestOnBorrow: func(conn redis.Conn, lastUsed time.Time) error {
			if time.Since(lastUsed) < redisHealthCheckInterval {
				return nil
			}
			_, err := conn.Do("PING")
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

func getRedisConnection(pool *redis.Pool) (redis.Conn, error) {
	if pool == nil {
		return nil, errRedisNotConnected
	}
	conn := pool.Get()
	if err := conn.Err(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

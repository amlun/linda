package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/amlun/linda/backend"
	"github.com/amlun/linda/internal/driverutil"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type configuration struct {
	pool    *pgxpool.Config
	timeout time.Duration
	schema  string
}

// parseConfiguration removes Linda options before pgx interprets the remaining
// query parameters as PostgreSQL settings. override is used by legacy Connect.
func parseConfiguration(rawURL string, override time.Duration) (configuration, error) {
	var result configuration
	u, err := url.Parse(rawURL)
	if err != nil {
		return result, fmt.Errorf("postgres URL: %w", err)
	}
	if (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Opaque != "" || u.Fragment != "" {
		return result, errors.New("postgres URL must be hierarchical, use postgres or postgresql, and have no fragment")
	}
	// Parse only Linda's own options with form-query rules. pgx follows libpq
	// URI rules: '+' is literal, '%20' is a space, and parameter order can
	// determine TLS alias precedence. Forward every other pair unchanged.
	query := make(url.Values)
	var forwarded []string
	for _, pair := range strings.Split(u.RawQuery, "&") {
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return result, fmt.Errorf("postgres query: %w", err)
		}
		if key != "timeout" && key != "schema" {
			forwarded = append(forwarded, pair)
			continue
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			return result, fmt.Errorf("postgres query: %w", err)
		}
		query.Add(key, value)
	}
	timeout, err := driverutil.ConnectionTimeout(&url.URL{RawQuery: query.Encode()})
	if err != nil {
		return result, err
	}
	schema := "public"
	if values, ok := query["schema"]; ok {
		if len(values) != 1 {
			return result, errors.New("postgres schema must be specified once")
		}
		schema = values[0]
	}
	if schema == "" || !utf8.ValidString(schema) || strings.ContainsRune(schema, 0) || len(schema) > 63 {
		return result, errors.New("postgres schema must be nonempty valid UTF-8 without NUL, at most 63 bytes")
	}
	u.RawQuery = strings.Join(forwarded, "&")
	pool, err := pgxpool.ParseConfig(u.String())
	if err != nil {
		return result, fmt.Errorf("postgres configuration: %w", err)
	}
	if override > 0 {
		timeout = override
	}
	// Bound background connection attempts as well as operations initiated below.
	if pool.ConnConfig.ConnectTimeout == 0 || pool.ConnConfig.ConnectTimeout > timeout {
		pool.ConnConfig.ConnectTimeout = timeout
	}
	return configuration{pool: pool, timeout: timeout, schema: schema}, nil
}

// resource is shared by a Store and its views. Its pointer never changes; closing
// cancels operations before waiting for pgxpool to return active connections.
// Standalone drivers own their resource, whereas Store views only borrow it.
type resource struct {
	pool      *pgxpool.Pool
	timeout   time.Duration
	schema    string
	jobs      string
	queue     string
	lifetime  context.Context
	cancel    context.CancelFunc
	closed    atomic.Bool
	closeOnce sync.Once
}

func openResource(ctx context.Context, rawURL string, override time.Duration) (*resource, error) {
	if ctx == nil {
		return nil, errors.New("postgres context must not be nil")
	}
	cfg, err := parseConfiguration(rawURL, override)
	if err != nil {
		return nil, err
	}
	connectCtx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(connectCtx, cfg.pool)
	if err != nil {
		return nil, fmt.Errorf("postgres pool: %w", err)
	}
	if err := pool.Ping(connectCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	lifetime, stop := context.WithCancel(context.Background())
	return &resource{
		pool: pool, timeout: cfg.timeout, schema: cfg.schema,
		jobs:     pgx.Identifier{cfg.schema, "linda_jobs"}.Sanitize(),
		queue:    pgx.Identifier{cfg.schema, "linda_queue"}.Sanitize(),
		lifetime: lifetime, cancel: stop,
	}, nil
}

func (r *resource) operation(ctx context.Context) (context.Context, func(), error) {
	if r == nil || r.closed.Load() {
		return nil, nil, backend.ErrNotConnected
	}
	if ctx == nil {
		return nil, nil, errors.New("postgres context must not be nil")
	}
	opCtx, cancel := context.WithTimeout(ctx, r.timeout)
	stop := context.AfterFunc(r.lifetime, cancel)
	return opCtx, func() { stop(); cancel() }, nil
}

func (r *resource) close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.cancel()
		r.pool.Close()
	})
}

type handle struct {
	mu       sync.RWMutex
	resource *resource
	owned    bool
}

func (h *handle) snapshot() *resource {
	h.mu.RLock()
	r := h.resource
	h.mu.RUnlock()
	return r
}

func (h *handle) connect(rawURL string, timeout time.Duration) error {
	if timeout <= 0 {
		return errors.New("postgres timeout must be positive")
	}
	// Establish the replacement before publishing it. Failed reconnects preserve
	// the current usable pool, including when this handle borrows a Store pool.
	r, err := openResource(context.Background(), rawURL, timeout)
	if err != nil {
		return err
	}
	h.mu.Lock()
	previous, owned := h.resource, h.owned
	h.resource, h.owned = r, true
	h.mu.Unlock()
	if owned {
		previous.close()
	}
	return nil
}

func (h *handle) close() {
	h.mu.Lock()
	r, owned := h.resource, h.owned
	h.resource, h.owned = nil, false
	h.mu.Unlock()
	if owned {
		r.close()
	}
}

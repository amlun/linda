package linda

import (
	"context"

	"github.com/amlun/linda/backend/postgres"
)

// PostgresBroker transports job IDs using PostgreSQL.
type PostgresBroker = postgres.Broker

// PostgresSaver persists job data using PostgreSQL.
type PostgresSaver = postgres.Saver

// PostgresStore owns a PostgreSQL pool shared by a broker and saver. Construct
// both views from the same store to enable transactional Enqueue and Finish.
type PostgresStore = postgres.Store

// NewPostgres opens a shared PostgreSQL store. Call Migrate explicitly to create
// the tables before first use, and Close to release the shared connection pool.
// Closing its broker or saver view does not close the caller-owned store.
func NewPostgres(ctx context.Context, rawURL string) (*PostgresStore, error) {
	return postgres.Open(ctx, rawURL)
}

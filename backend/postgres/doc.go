// Package postgres implements Linda storage using PostgreSQL and pgx connection
// pools. Open returns a Store whose Broker and Saver views can atomically enqueue
// and finish jobs. The caller owns the Store and must Close it; closing a view
// only detaches that view. Zero-value Broker and Saver support independent legacy
// Connect calls and own the pools opened by those calls.
//
// URLs accept PostgreSQL/pgx options plus schema (default public) and timeout
// (positive milliseconds, default 1000). Other URL settings retain their original
// encoding and order; use %20 for spaces, since '+' is literal. Migrate explicitly
// creates the tables and index in an existing schema. Opening a connection never
// changes the schema. Store transactions cover Linda's tables and do not join an
// application's independently opened transaction.
//
// Reservations use database time, fresh lease tokens and short SKIP LOCKED claims.
// No transaction remains open while a handler runs. Concurrent consumers do not
// provide strict FIFO ordering. Use the lease methods, or Store.Finish, to prevent
// expired workers from acknowledging a later delivery. Legacy Delete and Release
// identify reservations by job ID alone and provide weaker protection.
//
// Pairing either driver with Redis, or opening the broker and saver through
// separate Connect or factory calls, keeps the saved job and the queue ID in
// different operations. Only two views of one Store commit them together, and
// that transaction still excludes handler side effects.
package postgres

// Package redis implements Linda's Broker and Saver contracts using Redis.
// It can be imported independently of the Linda runtime. Broker and Saver each
// own a connection pool; saving job data and changing queue state are separate
// operations. The broker reserves and acknowledges IDs without lease tokens.
//
// Connect accepts redis or rediss URLs with authentication and database selection.
// Its timeout bounds connection setup and network reads/writes. Context methods
// support caller cancellation and deadlines, including connection initialization.
// Reservations, delays and periodic intervals are expressed in seconds. Broker
// queue names cannot end in ":reserved" or ":delayed", since these suffixes name
// internal sorted sets. Saver queue names remain independent of broker rules.
//
// The legacy saver Get method preserves redis.ErrNil. GetContext additionally
// matches backend.ErrJobNotFound via errors.Is for storage-independent callers.
package redis

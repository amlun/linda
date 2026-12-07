// Package redis implements Linda's Broker and Saver contracts using Redis.
// It can be imported independently of the Linda runtime.
//
// The legacy saver Get method preserves redis.ErrNil. GetContext additionally
// matches backend.ErrJobNotFound via errors.Is for storage-independent callers.
package redis

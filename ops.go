package linda

import (
	"context"
	"errors"
)

// QueueStats returns a logical snapshot of a queue. The broker must implement
// QueueInspector. The result is point-in-time and can change before the caller
// uses it. See QueueDepth for how ready, reserved and delayed are counted.
func QueueStats(ctx context.Context, broker Broker, queue string) (QueueDepth, error) {
	if ctx == nil {
		return QueueDepth{}, errors.New("linda queue stats context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return QueueDepth{}, err
	}
	if isNilDriver(broker) {
		return QueueDepth{}, errors.New("linda queue stats broker must not be nil")
	}
	inspector, ok := broker.(QueueInspector)
	if !ok {
		return QueueDepth{}, errors.New("linda broker does not support queue statistics")
	}
	return inspector.QueueStats(ctx, queue)
}

// Cancel removes a waiting job ID from the ready and delayed queues. It returns
// true when at least one pending entry was removed. A live reservation is not
// cancelled, and the saved record is left in place. The broker must implement
// JobCanceler.
func Cancel(ctx context.Context, broker Broker, queue, id string) (bool, error) {
	if ctx == nil {
		return false, errors.New("linda cancel context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if isNilDriver(broker) {
		return false, errors.New("linda cancel broker must not be nil")
	}
	canceler, ok := broker.(JobCanceler)
	if !ok {
		return false, errors.New("linda broker does not support job cancellation")
	}
	return canceler.Cancel(ctx, queue, id)
}

// RenewLease extends a live token lease by timeout seconds. The returned
// reservation keeps the original token and carries the new expiry. Expired or
// superseded leases return ErrLeaseLost. The broker must implement LeaseRenewer.
// Redis brokers do not, because they acknowledge by ID and have no token to renew.
func RenewLease(ctx context.Context, broker Broker, reservation Reservation, timeout int64) (Reservation, error) {
	if ctx == nil {
		return Reservation{}, errors.New("linda lease renewal context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	if isNilDriver(broker) {
		return Reservation{}, errors.New("linda lease renewal broker must not be nil")
	}
	renewer, ok := broker.(LeaseRenewer)
	if !ok {
		return Reservation{}, errors.New("linda broker does not support lease renewal")
	}
	return renewer.RenewLease(ctx, reservation, timeout)
}

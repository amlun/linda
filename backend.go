package linda

import "github.com/amlun/linda/backend"

// Optional storage capabilities are aliases of the shared backend contracts.
type (
	QueueValidator = backend.QueueValidator
	Reservation    = backend.Reservation
	LeaseBroker    = backend.LeaseBroker
	ContextBroker  = backend.ContextBroker
	ContextSaver   = backend.ContextSaver
	Completion     = backend.Completion
	AtomicBackend  = backend.AtomicBackend
	AtomicBroker   = backend.AtomicBroker
)

var (
	ErrJobNotFound  = backend.ErrJobNotFound
	ErrLeaseLost    = backend.ErrLeaseLost
	ErrJobExists    = backend.ErrJobExists
	ErrNotConnected = backend.ErrNotConnected
)

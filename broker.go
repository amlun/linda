package linda

import (
	"errors"
	neturl "net/url"
	"reflect"
	"sync"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/amlun/linda/internal/driverutil"
)

var UnknownBroker = errors.New("unknown broker scheme")

// Broker transports jobs between ready, reserved, and delayed queues.
// Implementations must support concurrent calls from pollers and workers.
type Broker = backend.Broker

var (
	brokerMutex     sync.RWMutex
	brokerFactories = map[string]func() Broker{
		"redis":      func() Broker { return &RedisBroker{} },
		"rediss":     func() Broker { return &RedisBroker{} },
		"postgres":   func() Broker { return &PostgresBroker{} },
		"postgresql": func() Broker { return &PostgresBroker{} },
	}
)

// RegisterBroker registers a custom driver. For independently connected instances,
// register a constructor with RegisterBrokerFactory instead.
// The supplied driver is reused on each NewBroker call for this scheme.
func RegisterBroker(scheme string, broker Broker) {
	if isNilDriver(broker) {
		panic("Register broker is nil")
	}
	RegisterBrokerFactory(scheme, func() Broker { return broker })
}

// RegisterBrokerFactory registers a constructor called for every NewBroker call.
// Constructors must return a new driver and support concurrent calls.
func RegisterBrokerFactory(scheme string, factory func() Broker) {
	if factory == nil {
		panic("Register broker factory is nil")
	}
	brokerMutex.Lock()
	brokerFactories[scheme] = factory
	brokerMutex.Unlock()
}

// NewBroker creates and connects a broker. The optional URL timeout is a positive
// number of milliseconds; it defaults to 1000.
func NewBroker(rawURL string) (Broker, error) {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	brokerMutex.RLock()
	factory, ok := brokerFactories[u.Scheme]
	brokerMutex.RUnlock()
	if !ok {
		return nil, UnknownBroker
	}
	timeout, err := connectionTimeout(u)
	if err != nil {
		return nil, err
	}
	b := factory()
	if isNilDriver(b) {
		return nil, errors.New("broker factory returned nil")
	}
	if err := b.Connect(rawURL, timeout); err != nil {
		return nil, err
	}
	return b, nil
}

func validateBrokerQueue(b Broker, queue string) error {
	if validator, ok := b.(QueueValidator); ok {
		return validator.ValidateQueue(queue)
	}
	return nil
}

func connectionTimeout(u *neturl.URL) (time.Duration, error) {
	return driverutil.ConnectionTimeout(u)
}

func isNilDriver(driver interface{}) bool {
	if driver == nil {
		return true
	}
	value := reflect.ValueOf(driver)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

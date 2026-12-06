package linda

import (
	"errors"
	"fmt"
	neturl "net/url"
	"reflect"
	"strconv"
	"sync"
	"time"
)

var UnknownBroker = errors.New("unknown broker scheme")

// Broker transports jobs between ready, reserved, and delayed queues.
// Implementations must support concurrent calls from pollers and workers.
type Broker interface {
	Connect(rawURL string, timeout time.Duration) error
	Close() error
	MigrateExpiredJobs(queue string)
	Reserve(queue string, timeout int64) (string, error)
	Delete(queue, id string) error
	Release(queue, id string, delay int64) error
	Push(queue, id string) error
	Later(queue, id string, delay int64) error
}

var (
	brokerMutex     sync.RWMutex
	brokerFactories = map[string]func() Broker{
		"redis":  func() Broker { return &RedisBroker{} },
		"rediss": func() Broker { return &RedisBroker{} },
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

func connectionTimeout(u *neturl.URL) (time.Duration, error) {
	query, err := neturl.ParseQuery(u.RawQuery)
	if err != nil {
		return 0, fmt.Errorf("invalid connection query: %w", err)
	}
	values, ok := query["timeout"]
	if !ok {
		return time.Second, nil
	}
	if len(values) != 1 {
		return 0, errors.New("timeout must be specified once")
	}
	milliseconds, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || milliseconds <= 0 || milliseconds > int64((1<<63-1)/time.Millisecond) {
		return 0, errors.New("timeout must be a positive number of milliseconds within time.Duration range")
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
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

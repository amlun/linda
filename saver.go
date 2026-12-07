package linda

import (
	"errors"
	neturl "net/url"
	"sync"

	"github.com/amlun/linda/backend"
)

var UnknownSaver = errors.New("unknown saver scheme")

// Saver stores job payloads and execution state.
// Implementations must support concurrent calls from workers.
type Saver = backend.Saver

var (
	saverMutex     sync.RWMutex
	saverFactories = map[string]func() Saver{
		"redis":      func() Saver { return &RedisSaver{} },
		"rediss":     func() Saver { return &RedisSaver{} },
		"postgres":   func() Saver { return &PostgresSaver{} },
		"postgresql": func() Saver { return &PostgresSaver{} },
	}
)

// RegisterSaver registers a custom driver. For independently connected instances,
// register a constructor with RegisterSaverFactory instead.
// The supplied driver is reused on each NewSaver call for this scheme.
func RegisterSaver(scheme string, saver Saver) {
	if isNilDriver(saver) {
		panic("Register saver is nil")
	}
	RegisterSaverFactory(scheme, func() Saver { return saver })
}

// RegisterSaverFactory registers a constructor called for every NewSaver call.
// Constructors must return a new driver and support concurrent calls.
func RegisterSaverFactory(scheme string, factory func() Saver) {
	if factory == nil {
		panic("Register saver factory is nil")
	}
	saverMutex.Lock()
	saverFactories[scheme] = factory
	saverMutex.Unlock()
}

// NewSaver creates and connects a saver. The optional URL timeout is a positive
// number of milliseconds; it defaults to 1000.
func NewSaver(rawURL string) (Saver, error) {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	saverMutex.RLock()
	factory, ok := saverFactories[u.Scheme]
	saverMutex.RUnlock()
	if !ok {
		return nil, UnknownSaver
	}
	timeout, err := connectionTimeout(u)
	if err != nil {
		return nil, err
	}
	s := factory()
	if isNilDriver(s) {
		return nil, errors.New("saver factory returned nil")
	}
	if err := s.Connect(rawURL, timeout); err != nil {
		return nil, err
	}
	return s, nil
}

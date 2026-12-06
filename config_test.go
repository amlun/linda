package linda

import (
	"strings"
	"testing"
	"time"
)

func TestRuntimeConfigValidation(t *testing.T) {
	Close()
	t.Cleanup(Close)
	tests := []struct {
		name   string
		change func(*Config)
		field  string
	}{
		{"empty queue", func(c *Config) { c.Queue = "" }, "queue"},
		{"blank queue", func(c *Config) { c.Queue = " \t\n" }, "queue"},
		{"zero timeout", func(c *Config) { c.Timeout = 0 }, "timeout"},
		{"negative timeout", func(c *Config) { c.Timeout = -1 }, "timeout"},
		{"zero interval", func(c *Config) { c.Interval = 0 }, "interval"},
		{"negative interval", func(c *Config) { c.Interval = -time.Second }, "interval"},
		{"zero workers", func(c *Config) { c.WorkerNum = 0 }, "worker"},
		{"negative workers", func(c *Config) { c.WorkerNum = -1 }, "worker"},
		{"negative pollers", func(c *Config) { c.PollerNum = -1 }, "poller"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := runtimeTestConfig()
			tt.change(&c)
			b, s := newRuntimeBroker(nil), newRuntimeSaver(nil)
			if err := Init(c, b, s); err == nil || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("Init = %v, want error mentioning %s", err, tt.field)
			}
			if err := Run(); err != ErrNotInitialized {
				t.Fatalf("invalid Init published a runtime: %v", err)
			}
			if _, closes, _ := b.counts(); closes != 0 {
				t.Fatal("invalid Init took ownership of broker")
			}
		})
	}
}

func TestRuntimeInitRejectsNilBackends(t *testing.T) {
	Close()
	t.Cleanup(Close)
	var nilBroker *runtimeFakeBroker
	var nilSaver *runtimeFakeSaver
	tests := []struct {
		name string
		b    Broker
		s    Saver
	}{
		{"nil broker", nil, newRuntimeSaver(nil)},
		{"typed nil broker", nilBroker, newRuntimeSaver(nil)},
		{"nil saver", newRuntimeBroker(nil), nil},
		{"typed nil saver", newRuntimeBroker(nil), nilSaver},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Init(runtimeTestConfig(), tt.b, tt.s); err == nil {
				t.Fatal("Init accepted nil backend")
			}
			if err := Run(); err != ErrNotInitialized {
				t.Fatalf("nil backend Init published a runtime: %v", err)
			}
		})
	}
}

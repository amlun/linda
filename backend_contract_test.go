package linda

import (
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/amlun/linda/backend"
	"github.com/amlun/linda/internal/backendtest"
)

func TestBackendContract(t *testing.T) {
	t.Run("Redis", func(t *testing.T) {
		backendtest.Run(t, func(t *testing.T) (backend.Broker, backend.Saver) {
			server := miniredis.RunT(t)
			rawURL := "redis://" + server.Addr()
			b, err := NewBroker(rawURL)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close() })
			s, err := NewSaver(rawURL)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			return b, s
		})
	})
	t.Run("Postgres", func(t *testing.T) {
		backendtest.Run(t, func(t *testing.T) (backend.Broker, backend.Saver) {
			store, _ := newPostgresIntegrationStore(t)
			return store.Broker(), store.Saver()
		})
	})
}

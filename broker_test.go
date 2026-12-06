package linda

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

type factoryBroker struct {
	url     string
	timeout time.Duration
	err     error
}

func (b *factoryBroker) Connect(url string, timeout time.Duration) error {
	b.url, b.timeout = url, timeout
	return b.err
}
func (*factoryBroker) Close() error                          { return nil }
func (*factoryBroker) MigrateExpiredJobs(string)             {}
func (*factoryBroker) Reserve(string, int64) (string, error) { return "", nil }
func (*factoryBroker) Delete(string, string) error           { return nil }
func (*factoryBroker) Release(string, string, int64) error   { return nil }
func (*factoryBroker) Push(string, string) error             { return nil }
func (*factoryBroker) Later(string, string, int64) error     { return nil }

type factorySaver struct {
	url     string
	timeout time.Duration
	err     error
}

func (s *factorySaver) Connect(url string, timeout time.Duration) error {
	s.url, s.timeout = url, timeout
	return s.err
}
func (*factorySaver) Close() error             { return nil }
func (*factorySaver) Put(*Job) error           { return nil }
func (*factorySaver) Get(string) (*Job, error) { return nil, nil }
func (*factorySaver) Delete(string) error      { return nil }

func TestDriverFactories(t *testing.T) {
	for _, timeout := range []struct {
		query string
		want  time.Duration
	}{
		{"", time.Second},
		{"?timeout=25", 25 * time.Millisecond},
	} {
		t.Run(timeout.query, func(t *testing.T) {
			RegisterBrokerFactory("factory-test", func() Broker { return &factoryBroker{} })
			RegisterSaverFactory("factory-test", func() Saver { return &factorySaver{} })
			url := "factory-test://backend/" + timeout.query
			b, err := NewBroker(url)
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewSaver(url)
			if err != nil {
				t.Fatal(err)
			}
			if got := b.(*factoryBroker); got.url != url || got.timeout != timeout.want {
				t.Fatalf("broker connection = %+v, want URL %q, timeout %v", got, url, timeout.want)
			}
			if got := s.(*factorySaver); got.url != url || got.timeout != timeout.want {
				t.Fatalf("saver connection = %+v, want URL %q, timeout %v", got, url, timeout.want)
			}
			otherB, err := NewBroker(url)
			if err != nil || otherB == b {
				t.Fatalf("broker factory must create independent instances: %v", err)
			}
			otherS, err := NewSaver(url)
			if err != nil || otherS == s {
				t.Fatalf("saver factory must create independent instances: %v", err)
			}
		})
	}
}

func TestDriverInvalidURLs(t *testing.T) {
	for _, url := range []string{
		"://invalid", "redis://localhost/?timeout=", "redis://localhost/?timeout=zero",
		"redis://localhost/?timeout=0", "redis://localhost/?timeout=-1",
		"redis://localhost/?timeout=9223372036854775807",
		"redis://localhost/?timeout=1&timeout=2", "redis://localhost/?timeout=%zz",
	} {
		t.Run(url, func(t *testing.T) {
			if _, err := NewBroker(url); err == nil {
				t.Error("NewBroker accepted invalid URL")
			}
			if _, err := NewSaver(url); err == nil {
				t.Error("NewSaver accepted invalid URL")
			}
		})
	}
	if _, err := NewBroker("unknown://backend"); !errors.Is(err, UnknownBroker) {
		t.Fatalf("unknown broker error = %v", err)
	}
	if _, err := NewSaver("unknown://backend"); !errors.Is(err, UnknownSaver) {
		t.Fatalf("unknown saver error = %v", err)
	}
}

func TestDriverConnectionErrors(t *testing.T) {
	want := errors.New("connection failed")
	RegisterBrokerFactory("connect-error", func() Broker { return &factoryBroker{err: want} })
	RegisterSaverFactory("connect-error", func() Saver { return &factorySaver{err: want} })
	if _, err := NewBroker("connect-error://backend"); !errors.Is(err, want) {
		t.Fatalf("broker Connect error = %v", err)
	}
	if _, err := NewSaver("connect-error://backend"); !errors.Is(err, want) {
		t.Fatalf("saver Connect error = %v", err)
	}
	RegisterBrokerFactory("nil-result", func() Broker { return (*factoryBroker)(nil) })
	RegisterSaverFactory("nil-result", func() Saver { return (*factorySaver)(nil) })
	if _, err := NewBroker("nil-result://backend"); err == nil {
		t.Error("accepted nil broker factory result")
	}
	if _, err := NewSaver("nil-result://backend"); err == nil {
		t.Error("accepted nil saver factory result")
	}
}

func TestLegacyDriverRegistration(t *testing.T) {
	b, s := &factoryBroker{}, &factorySaver{}
	RegisterBroker("legacy-test", b)
	RegisterSaver("legacy-test", s)
	gotB, err := NewBroker("legacy-test://backend")
	if err != nil || gotB != b {
		t.Fatalf("legacy broker = %v, %v", gotB, err)
	}
	gotS, err := NewSaver("legacy-test://backend")
	if err != nil || gotS != s {
		t.Fatalf("legacy saver = %v, %v", gotS, err)
	}
}

func TestNilDriverRegistrationPanics(t *testing.T) {
	for name, register := range map[string]func(){
		"broker":         func() { RegisterBroker("nil-test", nil) },
		"typed broker":   func() { RegisterBroker("nil-test", (*factoryBroker)(nil)) },
		"broker factory": func() { RegisterBrokerFactory("nil-test", nil) },
		"saver":          func() { RegisterSaver("nil-test", nil) },
		"typed saver":    func() { RegisterSaver("nil-test", (*factorySaver)(nil)) },
		"saver factory":  func() { RegisterSaverFactory("nil-test", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("nil registration did not panic")
				}
			}()
			register()
		})
	}
}

func TestConcurrentDriverRegistration(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Go(func() {
			RegisterBrokerFactory("concurrent-test", func() Broker { return &factoryBroker{} })
			RegisterSaverFactory("concurrent-test", func() Saver { return &factorySaver{} })
			if _, err := NewBroker("concurrent-test://backend"); err != nil {
				t.Error(err)
			}
			if _, err := NewSaver("concurrent-test://backend"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestRedisDriverInstancesAreIndependent(t *testing.T) {
	first, second := miniredis.RunT(t), miniredis.RunT(t)
	b1, err := NewBroker("redis://" + first.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b1.Close() })
	b2, err := NewBroker("redis://" + second.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b2.Close() })
	if b1 == b2 {
		t.Fatal("NewBroker reused a RedisBroker instance")
	}
	if err := b1.Push("isolation", "first"); err != nil {
		t.Fatal(err)
	}
	if !first.Exists("queue:isolation") || second.Exists("queue:isolation") {
		t.Fatal("first broker wrote to the second Redis server")
	}
	id, err := b1.Reserve("isolation", 60)
	if err != nil || id != "first" {
		t.Fatalf("first broker Reserve = %q, %v", id, err)
	}
	if err := b2.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b1.Push("isolation", "still-open"); err != nil {
		t.Fatalf("closing second broker affected first: %v", err)
	}

	s1, err := NewSaver("redis://" + first.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s1.Close() })
	s2, err := NewSaver("redis://" + second.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	if s1 == s2 {
		t.Fatal("NewSaver reused a RedisSaver instance")
	}
	job := &Job{ID: "isolation", Queue: "jobs", Payload: Payload{Class: "test"}}
	if err := s1.Put(job); err != nil {
		t.Fatal(err)
	}
	if second.Exists(fmt.Sprintf(JobInfoPrefix, job.ID)) {
		t.Fatal("first saver wrote to the second Redis server")
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := s1.Get(job.ID)
	if err != nil || got == nil || got.ID != job.ID {
		t.Fatalf("closing second saver affected first: %+v, %v", got, err)
	}
}

package linda

import (
	"fmt"
	"os"
	"testing"
)

func TestNewProcess(t *testing.T) {
	p, err := newProcess("test")
	if err != nil {
		t.Fatal(err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if p.Hostname != hostname || p.Pid != os.Getpid() || p.ID != "test" {
		t.Fatalf("process identity = %+v", p)
	}
	if got, want := p.String(), fmt.Sprintf("%s:%d-test", hostname, os.Getpid()); got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestProcessString(t *testing.T) {
	p := &process{Hostname: "host", Pid: 42, ID: "worker-3"}
	if got := p.String(); got != "host:42-worker-3" {
		t.Fatalf("String() = %q", got)
	}
}

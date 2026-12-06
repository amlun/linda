package linda

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestJobJSONRoundTrip(t *testing.T) {
	job := &Job{
		ID: "42", Queue: "mail", Period: 60, Retry: 3,
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Payload:   Payload{Class: "send", Args: []interface{}{"hello", float64(42), true, nil}},
		State: State{
			RunTimes: 5, Retries: 2,
			LastRunAt: time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC),
		},
	}
	data := job.String()
	if data == "" {
		t.Fatal("valid job serialized to an empty string")
	}
	var got Job
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&got, job) {
		t.Fatalf("job changed on JSON round trip: got %+v, want %+v", &got, job)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "queue", "period", "retry", "created_at", "payload", "state"} {
		if _, ok := fields[field]; !ok {
			t.Errorf("missing persisted field %q", field)
		}
	}
}

func TestJobStringUnsupportedPayload(t *testing.T) {
	job := &Job{Payload: Payload{Args: []interface{}{make(chan int)}}}
	if got := job.String(); got != "" {
		t.Fatalf("unsupported payload String() = %q", got)
	}
}

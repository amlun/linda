package backend

import (
	"encoding/json"
	"time"
)

// Job is a persisted job definition and its most recent execution state.
type Job struct {
	ID        string    `json:"id"`
	Queue     string    `json:"queue"`
	Period    int64     `json:"period"`
	Retry     int64     `json:"retry"`
	CreatedAt time.Time `json:"created_at"`
	Payload   Payload   `json:"payload"`
	State     State     `json:"state"`
}

// Payload names a registered handler and its JSON-serializable arguments.
type Payload struct {
	Class string        `json:"class"`
	Args  []interface{} `json:"args"`
}

// State records successes and consecutive failures of a job.
type State struct {
	RunTimes  int64     `json:"run_times"`
	LastRunAt time.Time `json:"last_run_at"`
	Retries   int64     `json:"retries"`
}

// String returns the JSON representation, or an empty string if encoding fails.
func (j *Job) String() string {
	data, err := json.Marshal(j)
	if err != nil {
		return ""
	}
	return string(data)
}

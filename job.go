package linda

import "github.com/amlun/linda/backend"

// Job is a persisted job definition and its most recent execution state.
// It is an alias so existing code can also use driver packages directly.
type Job = backend.Job

// Payload names a registered handler and its JSON-serializable arguments.
type Payload = backend.Payload

// State records successes and consecutive failures of a job.
type State = backend.State

package audit

import "time"

// RunFinished is the allowlisted terminal event shared by logs and webhooks.
// Do not add migration names, SQL, connection settings or raw errors here.
type RunFinished struct {
	Event        string    `json:"event"`
	InvocationID string    `json:"invocation_id"`
	RunID        string    `json:"run_id,omitempty"`
	OccurredAt   time.Time `json:"occurred_at"`
	Command      string    `json:"command"`
	Result       string    `json:"result"`
	Stage        string    `json:"stage"`
	DurationMS   int64     `json:"duration_ms"`
	Planned      int       `json:"planned"`
	Applied      int       `json:"applied"`
	RolledBack   int       `json:"rolled_back"`
	ErrorCode    string    `json:"error_code,omitempty"`
}

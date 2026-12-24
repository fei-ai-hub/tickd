package model

import (
	"encoding/json"
	"time"
)

// TaskType identifies the executor used for a task.
type TaskType string

const (
	TaskTypeShell TaskType = "shell"
	TaskTypeHTTP  TaskType = "http"
)

// ScheduleKind identifies how a task's next run time is calculated.
type ScheduleKind string

const (
	ScheduleCron     ScheduleKind = "cron"
	ScheduleInterval ScheduleKind = "interval"
	ScheduleOnce     ScheduleKind = "once"
)

// MisfirePolicy controls what happens when the scheduler has been down.
type MisfirePolicy string

const (
	MisfireSkip    MisfirePolicy = "skip"
	MisfireRunOnce MisfirePolicy = "run_once"
)

// ConcurrencyPolicy controls overlapping executions of the same task.
type ConcurrencyPolicy string

const (
	ConcurrencyForbid ConcurrencyPolicy = "forbid"
	ConcurrencyAllow  ConcurrencyPolicy = "allow"
)

// RunTrigger identifies what caused a run to be created.
type RunTrigger string

const (
	TriggerSchedule RunTrigger = "schedule"
	TriggerManual   RunTrigger = "manual"
	TriggerRetry    RunTrigger = "retry"
)

// RunStatus is the lifecycle state of a run.
type RunStatus string

const (
	RunQueued      RunStatus = "queued"
	RunRunning     RunStatus = "running"
	RunSucceeded   RunStatus = "succeeded"
	RunFailed      RunStatus = "failed"
	RunTimedOut    RunStatus = "timed_out"
	RunCanceled    RunStatus = "canceled"
	RunSkipped     RunStatus = "skipped"
	RunInterrupted RunStatus = "interrupted"
)

// Terminal reports whether s is a terminal run status.
func (s RunStatus) Terminal() bool {
	switch s {
	case RunSucceeded, RunFailed, RunTimedOut, RunCanceled, RunSkipped, RunInterrupted:
		return true
	default:
		return false
	}
}

// User is a persisted Web UI credential. The environment-provided password is
// only a bootstrap/reset secret; the password the user actually uses is stored
// here as a bcrypt hash.
type User struct {
	Role               string
	Username           string
	PasswordHash       []byte
	MustChangePassword bool
	// BootstrapHash is the SHA-256 fingerprint of the environment password
	// that was last used to seed or reset this account.
	BootstrapHash     string
	PasswordUpdatedAt time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// CheckinSite maps a discovered check-in plugin to its tickd task. The mapping
// is by task ID so renaming a generated task does not break the check-in page.
type CheckinSite struct {
	PluginID  string
	TaskID    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TaskGroup is a lightweight logical grouping for tasks. TaskCount is derived
// from active tasks currently assigned to the group.
type TaskGroup struct {
	ID          string
	Name        string
	Description string
	TaskCount   int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Task is a persisted task definition.
type Task struct {
	ID                  string
	Name                string
	Description         string
	GroupID             *string
	GroupName           string
	Type                TaskType
	Config              json.RawMessage
	ScheduleKind        ScheduleKind
	CronExpr            string
	IntervalSeconds     int
	RunAt               *time.Time
	Timezone            string
	Enabled             bool
	AlertEnabled        bool
	AlertOnSuccess      bool
	NextRunAt           *time.Time
	MisfirePolicy       MisfirePolicy
	ConcurrencyPolicy   ConcurrencyPolicy
	TimeoutSeconds      int
	MaxAttempts         int
	RetryBackoffSeconds int
	JitterSeconds       int
	Idempotent          bool
	Revision            int64
	Paused              bool
	CreatedAt           time.Time
	UpdatedAt           time.Time
	DeletedAt           *time.Time
}

// RunSnapshot is the immutable execution configuration captured when a run is
// created. Retries reuse the snapshot of the run they retry.
type RunSnapshot struct {
	TaskID              string            `json:"task_id"`
	TaskName            string            `json:"task_name"`
	TaskType            TaskType          `json:"task_type"`
	Config              json.RawMessage   `json:"config"`
	TimeoutSeconds      int               `json:"timeout_seconds"`
	MaxAttempts         int               `json:"max_attempts"`
	RetryBackoffSeconds int               `json:"retry_backoff_seconds"`
	Idempotent          bool              `json:"idempotent"`
	ConcurrencyPolicy   ConcurrencyPolicy `json:"concurrency_policy"`
	AlertEnabled        *bool             `json:"alert_enabled,omitempty"`
	AlertOnSuccess      *bool             `json:"alert_on_success,omitempty"`
}

// TaskRun is one attempt to execute a task.
type TaskRun struct {
	ID                   string
	TaskID               string
	TaskName             string
	TaskType             TaskType
	Trigger              RunTrigger
	Status               RunStatus
	AlertStatus          AlertStatus
	Attempt              int
	RetryOfRunID         *string
	ScheduledAt          time.Time
	StartedAt            *time.Time
	FinishedAt           *time.Time
	DurationMS           int64
	ExitCode             *int
	HTTPStatus           *int
	Error                string
	Reason               string
	Misfire              bool
	DispatchWhenDisabled bool
	ConfigSnapshot       json.RawMessage
	LogPath              string
	LogSize              int64
	LogTruncated         bool
	CancelRequested      bool
	CreatedAt            time.Time
}

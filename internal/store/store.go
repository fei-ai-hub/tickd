package store

import (
	"errors"
	"time"

	"tickd/internal/model"
)

var (
	// ErrNotFound indicates that a task or run does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict indicates a concurrent update, duplicate name, or illegal
	// state transition.
	ErrConflict = errors.New("conflict")
	// ErrQueueFull indicates that the pending run queue is at its limit.
	ErrQueueFull = errors.New("queue full")
	// ErrOverlap indicates that a forbidden task overlap was detected.
	ErrOverlap = errors.New("task already running")
)

// TaskFilter selects tasks for a paginated listing. GroupID selects all tasks
// when empty, ungrouped tasks when "none", or tasks in the exact group ID.
type TaskFilter struct {
	Enabled  *bool
	Type     string
	Query    string
	GroupID  string
	Page     int
	PageSize int
}

// RunFilter selects runs for a paginated listing.
type RunFilter struct {
	TaskID   string
	Status   string
	Trigger  string
	From     *time.Time
	To       *time.Time
	Page     int
	PageSize int
}

// Page is a generic paginated result.
type Page[T any] struct {
	Items    []T
	Total    int
	Page     int
	PageSize int
}

// RunFinish contains the fields written when a running attempt completes.
type RunFinish struct {
	Status       model.RunStatus
	FinishedAt   time.Time
	DurationMS   int64
	ExitCode     *int
	HTTPStatus   *int
	Error        string
	Reason       string
	LogPath      string
	LogSize      int64
	LogTruncated bool
}

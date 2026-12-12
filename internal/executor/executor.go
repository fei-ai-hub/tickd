package executor

import (
	"context"
	"fmt"
	"io"

	"tickd/internal/model"
)

// Result is the outcome of one execution attempt.
type Result struct {
	ExitCode   *int
	HTTPStatus *int
	Retryable  bool
	Err        error
}

// Executor runs a task snapshot.
type Executor interface {
	Execute(ctx context.Context, snapshot model.RunSnapshot, log io.Writer) Result
}

// New returns the executor for a task type.
func New(taskType model.TaskType, workdirRoot string, allowedHosts []string) (Executor, error) {
	switch taskType {
	case model.TaskTypeShell:
		return &ShellExecutor{WorkdirRoot: workdirRoot, WaitDelay: killGrace}, nil
	case model.TaskTypeHTTP:
		return &HTTPExecutor{AllowedHosts: allowedHosts}, nil
	default:
		return nil, fmt.Errorf("unsupported task type %q", taskType)
	}
}

package snapshot

import (
	"encoding/json"
	"fmt"

	"tickd/internal/model"
)

// Build captures the immutable execution configuration for a run.
func Build(task *model.Task) (json.RawMessage, error) {
	alertEnabled := task.AlertEnabled
	alertOnSuccess := task.AlertOnSuccess
	snap := model.RunSnapshot{
		TaskID:              task.ID,
		TaskName:            task.Name,
		TaskType:            task.Type,
		Config:              task.Config,
		TimeoutSeconds:      task.TimeoutSeconds,
		MaxAttempts:         task.MaxAttempts,
		RetryBackoffSeconds: task.RetryBackoffSeconds,
		Idempotent:          task.Idempotent,
		ConcurrencyPolicy:   task.ConcurrencyPolicy,
		AlertEnabled:        &alertEnabled,
		AlertOnSuccess:      &alertOnSuccess,
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("marshal run snapshot: %w", err)
	}
	return data, nil
}

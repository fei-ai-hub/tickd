package snapshot_test

import (
	"encoding/json"
	"testing"

	"tickd/internal/model"
	"tickd/internal/snapshot"
)

func TestBuildCapturesAlertEnabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		task := &model.Task{ID: "task-1", Name: "t", Type: model.TaskTypeShell,
			Config: json.RawMessage(`{"command":"true"}`), TimeoutSeconds: 5, MaxAttempts: 1,
			RetryBackoffSeconds: 1, ConcurrencyPolicy: model.ConcurrencyForbid, AlertEnabled: enabled}
		raw, err := snapshot.Build(task)
		if err != nil {
			t.Fatal(err)
		}
		var got model.RunSnapshot
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.AlertEnabled == nil || *got.AlertEnabled != enabled {
			t.Fatalf("snapshot = %s", raw)
		}
	}
	var legacy model.RunSnapshot
	if err := json.Unmarshal([]byte(`{"task_id":"old","task_name":"legacy"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.AlertEnabled != nil {
		t.Fatalf("legacy AlertEnabled = %v, want nil", *legacy.AlertEnabled)
	}
	if legacy.AlertOnSuccess != nil {
		t.Fatalf("legacy AlertOnSuccess = %v, want nil", *legacy.AlertOnSuccess)
	}
}

func TestBuildCapturesAlertOnSuccess(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		task := &model.Task{ID: "task-1", Name: "t", Type: model.TaskTypeShell,
			Config: json.RawMessage(`{"command":"true"}`), TimeoutSeconds: 5, MaxAttempts: 1,
			RetryBackoffSeconds: 1, ConcurrencyPolicy: model.ConcurrencyForbid,
			AlertEnabled: true, AlertOnSuccess: enabled}
		raw, err := snapshot.Build(task)
		if err != nil {
			t.Fatal(err)
		}
		var got model.RunSnapshot
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.AlertOnSuccess == nil || *got.AlertOnSuccess != enabled {
			t.Fatalf("snapshot = %s", raw)
		}
	}
}

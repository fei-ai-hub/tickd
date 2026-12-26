package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
)

func createAlertTestRun(t *testing.T, st *SQLiteStore, ctx context.Context, now time.Time) (*model.Task, *model.TaskRun) {
	t.Helper()
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	return task, run
}

func TestSetRunAlertStatusAndRunSelects(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task, run := createAlertTestRun(t, st, ctx, now)

	if err := st.SetRunAlertStatus(ctx, run.ID, model.AlertStatusPending); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusPending {
		t.Fatalf("GetRun alert status = %q, want %q", got.AlertStatus, model.AlertStatusPending)
	}

	page, err := st.ListRuns(ctx, RunFilter{TaskID: task.ID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].AlertStatus != model.AlertStatusPending {
		t.Fatalf("ListRuns items = %+v, want alert status %q", page.Items, model.AlertStatusPending)
	}

	if err := st.SetRunAlertStatus(ctx, "missing", model.AlertStatusFailed); err != nil {
		t.Fatalf("SetRunAlertStatus missing run error = %v, want nil", err)
	}
}

func TestMarkPendingRunAlertsFailed(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, pendingRun := createAlertTestRun(t, st, ctx, now)
	_, sentRun := createAlertTestRun(t, st, ctx, now)
	if err := st.SetRunAlertStatus(ctx, pendingRun.ID, model.AlertStatusPending); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunAlertStatus(ctx, sentRun.ID, model.AlertStatusSent); err != nil {
		t.Fatal(err)
	}

	count, err := st.MarkPendingRunAlertsFailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("MarkPendingRunAlertsFailed count = %d, want 1", count)
	}
	got, err := st.GetRun(ctx, pendingRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusFailed {
		t.Fatalf("pending run alert status = %q, want failed", got.AlertStatus)
	}
	got, err = st.GetRun(ctx, sentRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusSent {
		t.Fatalf("sent run alert status = %q, want sent", got.AlertStatus)
	}
	count, err = st.MarkPendingRunAlertsFailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("second MarkPendingRunAlertsFailed count = %d, want 0", count)
	}
}

func TestRecordRunAlertOutcomeAggregates(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	cases := []struct {
		name        string
		reason      string
		deliveries  []model.RunAlertDelivery
		wantStatus  model.AlertStatus
		wantDetails []model.RunAlertDelivery
	}{
		{
			name: "all success",
			deliveries: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliverySuccess},
				{Target: "notify_hub", Status: model.AlertDeliverySuccess},
			},
			wantStatus: model.AlertStatusSent,
			wantDetails: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliverySuccess},
				{Target: "notify_hub", Status: model.AlertDeliverySuccess},
			},
		},
		{
			name: "partial success",
			deliveries: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliverySuccess},
				{Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "boom"},
			},
			wantStatus: model.AlertStatusPartial,
			wantDetails: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliverySuccess},
				{Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "boom"},
			},
		},
		{
			name: "all failed",
			deliveries: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliveryFailed, Error: "boom"},
				{Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "bang"},
			},
			wantStatus: model.AlertStatusFailed,
			wantDetails: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliveryFailed, Error: "boom"},
				{Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "bang"},
			},
		},
		{
			name:   "all dropped",
			reason: "queue_full",
			deliveries: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliveryDropped, Error: "alert queue full"},
				{Target: "notify_hub", Status: model.AlertDeliveryDropped, Error: "alert queue full"},
			},
			wantStatus: model.AlertStatusDropped,
			wantDetails: []model.RunAlertDelivery{
				{Target: "webhook", Status: model.AlertDeliveryDropped, Error: "alert queue full"},
				{Target: "notify_hub", Status: model.AlertDeliveryDropped, Error: "alert queue full"},
			},
		},
		{
			name:        "no deliveries queue full",
			reason:      "queue_full",
			wantStatus:  model.AlertStatusDropped,
			wantDetails: []model.RunAlertDelivery{},
		},
		{
			name:        "no deliveries disabled",
			reason:      "disabled",
			wantStatus:  model.AlertStatusUnconfigured,
			wantDetails: []model.RunAlertDelivery{},
		},
		{
			name:        "no deliveries empty reason",
			reason:      "",
			wantStatus:  model.AlertStatusFailed,
			wantDetails: []model.RunAlertDelivery{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			_, run := createAlertTestRun(t, st, ctx, now)
			if err := st.RecordRunAlertOutcome(ctx, run.ID, tc.reason, tc.deliveries); err != nil {
				t.Fatal(err)
			}
			got, err := st.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.AlertStatus != tc.wantStatus {
				t.Fatalf("alert status = %q, want %q", got.AlertStatus, tc.wantStatus)
			}
			details, err := st.ListRunAlertDeliveries(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if details == nil {
				t.Fatal("ListRunAlertDeliveries returned nil slice")
			}
			if len(details) != len(tc.wantDetails) {
				t.Fatalf("deliveries = %+v, want %+v", details, tc.wantDetails)
			}
			for i, want := range tc.wantDetails {
				got := details[i]
				if got.Target != want.Target || got.Status != want.Status || got.Error != want.Error {
					t.Fatalf("delivery[%d] = {target:%q status:%q error:%q}, want {target:%q status:%q error:%q}",
						i, got.Target, got.Status, got.Error, want.Target, want.Status, want.Error)
				}
			}
		})
	}

	t.Run("repeated upsert updates existing rows", func(t *testing.T) {
		st := newTestStore(t)
		_, run := createAlertTestRun(t, st, ctx, now)
		if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
			{RunID: run.ID, Target: "webhook", Status: model.AlertDeliveryFailed, Error: "boom"},
			{RunID: run.ID, Target: "notify_hub", Status: model.AlertDeliverySuccess},
		}); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetRun(ctx, run.ID)
		if err != nil || got.AlertStatus != model.AlertStatusPartial {
			t.Fatalf("first outcome status = %+v err=%v, want partial", got, err)
		}

		if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
			{RunID: run.ID, Target: "webhook", Status: model.AlertDeliverySuccess},
			{RunID: run.ID, Target: "notify_hub", Status: model.AlertDeliverySuccess},
		}); err != nil {
			t.Fatal(err)
		}
		got, err = st.GetRun(ctx, run.ID)
		if err != nil || got.AlertStatus != model.AlertStatusSent {
			t.Fatalf("second outcome status = %+v err=%v, want sent", got, err)
		}
		details, err := st.ListRunAlertDeliveries(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(details) != 2 {
			t.Fatalf("deliveries count = %d, want 2: %+v", len(details), details)
		}
		wantTargets := []string{"webhook", "notify_hub"}
		for i, target := range wantTargets {
			if details[i].Target != target || details[i].Status != model.AlertDeliverySuccess || details[i].Error != "" {
				t.Fatalf("delivery[%d] = %+v, want target %q success with empty error", i, details[i], target)
			}
		}
	})

	t.Run("aggregate uses all persisted deliveries", func(t *testing.T) {
		st := newTestStore(t)
		_, run := createAlertTestRun(t, st, ctx, now)
		if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
			{RunID: run.ID, Target: "webhook", Status: model.AlertDeliveryFailed, Error: "webhook failed"},
			{RunID: run.ID, Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "notify hub failed"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
			{RunID: run.ID, Target: "webhook", Status: model.AlertDeliverySuccess},
		}); err != nil {
			t.Fatal(err)
		}
		got, err := st.GetRun(ctx, run.ID)
		if err != nil || got.AlertStatus != model.AlertStatusPartial {
			t.Fatalf("status after partial update = %+v err=%v, want partial", got, err)
		}
		details, err := st.ListRunAlertDeliveries(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(details) != 2 {
			t.Fatalf("deliveries count = %d, want 2: %+v", len(details), details)
		}
		if details[0].Target != "webhook" || details[0].Status != model.AlertDeliverySuccess || details[0].Error != "" {
			t.Fatalf("webhook delivery = %+v, want success with empty error", details[0])
		}
		if details[1].Target != "notify_hub" || details[1].Status != model.AlertDeliveryFailed || details[1].Error != "notify hub failed" {
			t.Fatalf("notify_hub delivery = %+v, want preserved failure", details[1])
		}
	})
}

func TestRecordRunAlertOutcomeTruncatesErrorAndIgnoresMissingRun(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, run := createAlertTestRun(t, st, ctx, now)

	longErr := strings.Repeat("错", 2048)
	updatedAt := now.Add(2 * time.Second)
	if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
		{RunID: run.ID, Target: "webhook", Status: model.AlertDeliveryFailed, Error: longErr, UpdatedAt: updatedAt},
	}); err != nil {
		t.Fatal(err)
	}
	details, err := st.ListRunAlertDeliveries(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(details) != 1 {
		t.Fatalf("deliveries = %+v, want 1", details)
	}
	if got := len([]rune(details[0].Error)); got != 1024 {
		t.Fatalf("stored error rune length = %d, want 1024", got)
	}
	if want := strings.Repeat("错", 1024); details[0].Error != want {
		t.Fatalf("stored error = %q, want first 1024 runes", details[0].Error)
	}
	if !details[0].UpdatedAt.Equal(updatedAt) {
		t.Fatalf("delivery updated_at = %v, want %v", details[0].UpdatedAt, updatedAt)
	}

	if err := st.RecordRunAlertOutcome(ctx, "missing-run", "", []model.RunAlertDelivery{
		{RunID: "missing-run", Target: "webhook", Status: model.AlertDeliverySuccess},
	}); err != nil {
		t.Fatalf("RecordRunAlertOutcome missing run error = %v, want nil", err)
	}
	missingDetails, err := st.ListRunAlertDeliveries(ctx, "missing-run")
	if err != nil {
		t.Fatal(err)
	}
	if missingDetails == nil || len(missingDetails) != 0 {
		t.Fatalf("missing run deliveries = %#v, want non-nil empty slice", missingDetails)
	}
}

func TestRunAlertDeliveriesCascadeOnTaskDelete(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task, run := createAlertTestRun(t, st, ctx, now)

	if err := st.RecordRunAlertOutcome(ctx, run.ID, "", []model.RunAlertDelivery{
		{RunID: run.ID, Target: "webhook", Status: model.AlertDeliverySuccess, UpdatedAt: now},
		{RunID: run.ID, Target: "notify_hub", Status: model.AlertDeliverySuccess, UpdatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := st.SoftDeleteTask(ctx, task.ID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	details, err := st.ListRunAlertDeliveries(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if details == nil || len(details) != 0 {
		t.Fatalf("deliveries after task delete = %#v, want non-nil empty slice", details)
	}
}

package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestTaskAlertEnabledRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	task.AlertEnabled = false
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil || got.AlertEnabled {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	got.AlertEnabled = true
	if err := st.UpdateTask(ctx, got, got.Revision, got.NextRunAt, "", now); err != nil {
		t.Fatal(err)
	}
	again, err := st.GetTask(ctx, task.ID)
	if err != nil || !again.AlertEnabled {
		t.Fatalf("again=%+v err=%v", again, err)
	}
}

func TestTaskAlertOnSuccessRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if task.AlertOnSuccess {
		t.Fatal("new test task AlertOnSuccess = true, want false")
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil || got.AlertOnSuccess {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	got.AlertOnSuccess = true
	if err := st.UpdateTask(ctx, got, got.Revision, got.NextRunAt, "", now); err != nil {
		t.Fatal(err)
	}
	again, err := st.GetTask(ctx, task.ID)
	if err != nil || !again.AlertOnSuccess {
		t.Fatalf("again=%+v err=%v", again, err)
	}
	page, err := st.ListTasks(ctx, TaskFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || !page.Items[0].AlertOnSuccess {
		t.Fatalf("list tasks = %+v, want alert_on_success true", page.Items)
	}
}

func TestListTasksIncludesAlertEnabled(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, enabled := range []bool{true, false} {
		task := newTestTask(t, now.Add(time.Minute))
		task.Name += map[bool]string{true: "-on", false: "-off"}[enabled]
		task.AlertEnabled = enabled
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.ListTasks(ctx, TaskFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("total = %d", page.Total)
	}
	seen := make(map[bool]bool, len(page.Items))
	for _, item := range page.Items {
		seen[item.AlertEnabled] = true
	}
	if !seen[true] || !seen[false] {
		t.Fatalf("alert_enabled values = %+v", page.Items)
	}
}

func tableColumns(t *testing.T, st *SQLiteStore, table string) map[string]struct {
	notNull      bool
	defaultValue sql.NullString
	pk           int
} {
	t.Helper()
	rows, err := st.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := make(map[string]struct {
		notNull      bool
		defaultValue sql.NullString
		pk           int
	})
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notNull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = struct {
			notNull      bool
			defaultValue sql.NullString
			pk           int
		}{notNull: notNull != 0, defaultValue: dflt, pk: pk}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return columns
}

func TestTaskAlertMigrationSchema(t *testing.T) {
	st := newTestStore(t)
	taskCols := tableColumns(t, st, "tasks")
	alertCol, ok := taskCols["alert_enabled"]
	if !ok {
		t.Fatal("tasks.alert_enabled column missing")
	}
	if !alertCol.notNull || !alertCol.defaultValue.Valid || alertCol.defaultValue.String != "1" {
		t.Fatalf("tasks.alert_enabled = %+v", alertCol)
	}
	successCol, ok := taskCols["alert_on_success"]
	if !ok {
		t.Fatal("tasks.alert_on_success column missing")
	}
	if !successCol.notNull || !successCol.defaultValue.Valid || successCol.defaultValue.String != "0" {
		t.Fatalf("tasks.alert_on_success = %+v", successCol)
	}

	runCols := tableColumns(t, st, "task_runs")
	statusCol, ok := runCols["alert_status"]
	if !ok {
		t.Fatal("task_runs.alert_status column missing")
	}
	if !statusCol.notNull || !statusCol.defaultValue.Valid || statusCol.defaultValue.String != "''" {
		t.Fatalf("task_runs.alert_status = %+v", statusCol)
	}
}

func TestRunAlertDeliveriesSchema(t *testing.T) {
	st := newTestStore(t)
	cols := tableColumns(t, st, "run_alert_deliveries")
	wantOrder := []string{"run_id", "target", "status", "error", "updated_at"}
	for i, name := range wantOrder {
		col, ok := cols[name]
		if !ok {
			t.Fatalf("run_alert_deliveries.%s missing", name)
		}
		if name != "error" && !col.notNull {
			t.Fatalf("run_alert_deliveries.%s must be NOT NULL", name)
		}
		if name == "error" && (!col.defaultValue.Valid || col.defaultValue.String != "''") {
			t.Fatalf("run_alert_deliveries.error = %+v", col)
		}
		if i < 2 {
			wantPK := i + 1
			if col.pk != wantPK {
				t.Fatalf("run_alert_deliveries.%s pk position = %d, want %d", name, col.pk, wantPK)
			}
		} else if col.pk != 0 {
			t.Fatalf("run_alert_deliveries.%s should not be part of primary key", name)
		}
	}

	fkRows, err := st.db.Query(`PRAGMA foreign_key_list(run_alert_deliveries)`)
	if err != nil {
		t.Fatal(err)
	}
	defer fkRows.Close()
	foundFK := false
	for fkRows.Next() {
		var id, seq int
		var table, from, to, onUpdate, onDelete, match string
		if err := fkRows.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			t.Fatal(err)
		}
		if table == "task_runs" && from == "run_id" && to == "id" && onDelete == "CASCADE" {
			foundFK = true
		}
	}
	if err := fkRows.Err(); err != nil {
		t.Fatal(err)
	}
	if !foundFK {
		t.Fatal("run_alert_deliveries missing FK run_id -> task_runs(id) ON DELETE CASCADE")
	}

	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `
		INSERT INTO run_alert_deliveries (run_id, target, status, error, updated_at)
		VALUES (?, 'webhook', 'failed', 'boom', ?)`, run.ID, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`INSERT INTO run_alert_deliveries (run_id, target, status, error, updated_at) VALUES ('` + run.ID + `', 'slack', 'success', '', 1)`,
		`INSERT INTO run_alert_deliveries (run_id, target, status, error, updated_at) VALUES ('` + run.ID + `', 'notify_hub', 'ok', '', 1)`,
		`INSERT INTO run_alert_deliveries (run_id, target, status, error, updated_at) VALUES ('` + run.ID + `', 'webhook', 'success', '', 1)`,
	} {
		if _, err := st.db.ExecContext(ctx, bad); err == nil {
			t.Fatalf("expected constraint error for %q", bad)
		}
	}
	var defaultStatus string
	if err := st.db.QueryRowContext(ctx,
		`SELECT alert_status FROM task_runs WHERE id = ?`, run.ID).Scan(&defaultStatus); err != nil {
		t.Fatal(err)
	}
	if defaultStatus != "" {
		t.Fatalf("default alert_status = %q, want empty", defaultStatus)
	}
	if _, err := st.db.ExecContext(ctx, `DELETE FROM task_runs WHERE id = ?`, run.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM run_alert_deliveries WHERE run_id = ?`, run.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("deliveries after run delete = %d, want 0", count)
	}
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"tickd/internal/model"
)

func newTestTaskGroup(t *testing.T, name, description string) *model.TaskGroup {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	return &model.TaskGroup{
		ID:          uuid.NewString(),
		Name:        name,
		Description: description,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func TestTaskGroupsCRUDAndDeleteUnassignsTasks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	group := newTestTaskGroup(t, "每日签到", "签到相关任务")
	if err := st.CreateTaskGroup(ctx, group); err != nil {
		t.Fatal(err)
	}

	got, err := st.GetTaskGroup(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != group.ID || got.Name != group.Name || got.Description != group.Description ||
		!got.CreatedAt.Equal(group.CreatedAt) || !got.UpdatedAt.Equal(group.UpdatedAt) || got.TaskCount != 0 {
		t.Fatalf("got group = %+v, want %+v", got, group)
	}

	groups, err := st.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].ID != group.ID || groups[0].Name != group.Name ||
		groups[0].Description != group.Description || groups[0].TaskCount != 0 {
		t.Fatalf("listed groups = %+v", groups)
	}

	if _, err := st.GetTaskGroup(ctx, "missing-group"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing group error = %v, want ErrNotFound", err)
	}

	duplicate := newTestTaskGroup(t, group.Name, "duplicate")
	if err := st.CreateTaskGroup(ctx, duplicate); !errors.Is(err, ErrConflict) {
		t.Fatalf("create duplicate group error = %v, want ErrConflict", err)
	}

	second := newTestTaskGroup(t, "运维任务", "日常运维")
	second.CreatedAt = group.CreatedAt.Add(time.Second)
	second.UpdatedAt = second.CreatedAt
	if err := st.CreateTaskGroup(ctx, second); err != nil {
		t.Fatal(err)
	}

	second.Name = group.Name
	if err := st.UpdateTaskGroup(ctx, second); !errors.Is(err, ErrConflict) {
		t.Fatalf("update duplicate group error = %v, want ErrConflict", err)
	}

	missing := newTestTaskGroup(t, "不存在", "")
	if err := st.UpdateTaskGroup(ctx, missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing group error = %v, want ErrNotFound", err)
	}

	firstNext := time.Now().UTC().Truncate(time.Millisecond).Add(time.Minute)
	secondNext := time.Now().UTC().Truncate(time.Millisecond).Add(2 * time.Minute)
	first := newTestTask(t, firstNext)
	first.Name = "grouped-first"
	groupID := group.ID
	first.GroupID = &groupID
	if err := st.CreateTask(ctx, first); err != nil {
		t.Fatal(err)
	}
	secondTask := newTestTask(t, secondNext)
	secondTask.Name = "grouped-second"
	secondTask.GroupID = &groupID
	if err := st.CreateTask(ctx, secondTask); err != nil {
		t.Fatal(err)
	}

	got, err = st.GetTaskGroup(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskCount != 2 {
		t.Fatalf("task_count = %d, want 2", got.TaskCount)
	}
	groups, err = st.ListTaskGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].ID != group.ID || groups[0].TaskCount != 2 || groups[1].ID != second.ID {
		t.Fatalf("listed groups after task assignment = %+v", groups)
	}

	softDeleteAt := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := st.SoftDeleteTask(ctx, secondTask.ID, softDeleteAt); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetTaskGroup(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TaskCount != 1 {
		t.Fatalf("task_count after soft delete = %d, want 1", got.TaskCount)
	}

	before, err := st.GetTask(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	unassigned, err := st.DeleteTaskGroup(ctx, group.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unassigned != 1 {
		t.Fatalf("unassigned count = %d, want 1", unassigned)
	}
	if _, err := st.DeleteTaskGroup(ctx, group.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeated delete error = %v, want ErrNotFound", err)
	}
	if _, err := st.GetTaskGroup(ctx, group.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted group error = %v, want ErrNotFound", err)
	}

	after, err := st.GetTask(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.GroupID != nil || after.GroupName != "" {
		t.Fatalf("task group after delete = (%v, %q), want ungrouped", after.GroupID, after.GroupName)
	}
	if after.Revision != before.Revision || !after.UpdatedAt.Equal(before.UpdatedAt) ||
		(after.NextRunAt == nil) != (before.NextRunAt == nil) ||
		(after.NextRunAt != nil && !after.NextRunAt.Equal(*before.NextRunAt)) {
		t.Fatalf("delete group modified task: before=%+v after=%+v", before, after)
	}

	var softDeletedGroupID sql.NullString
	if err := st.db.QueryRowContext(ctx, `SELECT group_id FROM tasks WHERE id = ?`, secondTask.ID).Scan(&softDeletedGroupID); err != nil {
		t.Fatal(err)
	}
	if softDeletedGroupID.Valid {
		t.Fatalf("soft-deleted task group_id = %q, want NULL", softDeletedGroupID.String)
	}

	after.GroupID = &groupID
	after.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, after, after.Revision, after.NextRunAt, "", after.UpdatedAt); !errors.Is(err, ErrConflict) {
		t.Fatalf("update task with deleted group error = %v, want ErrConflict", err)
	}
}

func TestMigration009PreservesExistingTasks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")

	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()
	legacyDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacyDB.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	type migrationFile struct {
		name    string
		version int
	}
	var legacyMigrations []migrationFile
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version, err := migrationVersion(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if version <= 8 {
			legacyMigrations = append(legacyMigrations, migrationFile{name: entry.Name(), version: version})
		}
	}
	sort.Slice(legacyMigrations, func(i, j int) bool {
		return legacyMigrations[i].version < legacyMigrations[j].version
	})
	if len(legacyMigrations) != 8 {
		t.Fatalf("legacy migrations = %d, want 8", len(legacyMigrations))
	}
	for _, migration := range legacyMigrations {
		script, err := migrationFS.ReadFile("migrations/" + migration.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacyDB.ExecContext(ctx, string(script)); err != nil {
			t.Fatalf("apply legacy migration %s: %v", migration.name, err)
		}
		if _, err := legacyDB.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			migration.version, int64(1000+migration.version)); err != nil {
			t.Fatal(err)
		}
	}

	createdAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	updatedAt := createdAt.Add(time.Second)
	nextRunAt := createdAt.Add(time.Minute)
	taskID := "legacy-task-1"
	if _, err := legacyDB.ExecContext(ctx, `
		INSERT INTO tasks (
			id, name, description, type, config_json, schedule_kind, cron_expr,
			interval_seconds, run_at, timezone, enabled, alert_enabled, next_run_at,
			misfire_policy, concurrency_policy, timeout_seconds, max_attempts,
			retry_backoff_seconds, jitter_seconds, idempotent, revision, paused,
			created_at, updated_at, deleted_at
		) VALUES (?, ?, ?, ?, ?, ?, NULL, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		taskID, "legacy-task", "legacy description", "shell", `{"command":"echo hi"}`,
		"interval", 120, "Asia/Shanghai", 1, 0, timeToMillis(nextRunAt),
		"run_once", "allow", 30, 3, 10, 5, 1, 7, 1,
		timeToMillis(createdAt), timeToMillis(updatedAt),
	); err != nil {
		t.Fatal(err)
	}

	runID := "legacy-run-1"
	if _, err := legacyDB.ExecContext(ctx, `
		INSERT INTO task_runs (
			id, task_id, task_name, task_type, trigger, status, attempt,
			scheduled_at, started_at, finished_at, duration_ms, exit_code,
			config_snapshot_json, log_path, log_size, alert_status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, taskID, "legacy-task", "shell", "schedule", "succeeded", 1,
		timeToMillis(createdAt), timeToMillis(createdAt.Add(time.Millisecond)),
		timeToMillis(createdAt.Add(2*time.Millisecond)), 1, 0,
		`{"task_id":"legacy-task-1","task_name":"legacy-task","task_type":"shell"}`,
		"runs/legacy-run-1.log", 12, "sent", timeToMillis(createdAt),
	); err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, path, []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var version int
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 11 {
		t.Fatalf("migration version = %d, want 11", version)
	}

	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != "legacy-task" || task.Description != "legacy description" || task.Type != model.TaskTypeShell ||
		string(task.Config) != `{"command":"echo hi"}` || task.ScheduleKind != model.ScheduleInterval ||
		task.IntervalSeconds != 120 || task.Timezone != "Asia/Shanghai" || !task.Enabled || task.AlertEnabled ||
		task.NextRunAt == nil || !task.NextRunAt.Equal(nextRunAt) || task.MisfirePolicy != model.MisfireRunOnce ||
		task.ConcurrencyPolicy != model.ConcurrencyAllow || task.TimeoutSeconds != 30 ||
		task.MaxAttempts != 3 || task.RetryBackoffSeconds != 10 || task.JitterSeconds != 5 ||
		!task.Idempotent || task.Revision != 7 || !task.Paused ||
		!task.CreatedAt.Equal(createdAt) || !task.UpdatedAt.Equal(updatedAt) || task.DeletedAt != nil {
		t.Fatalf("migrated task = %+v", task)
	}
	if task.GroupID != nil || task.GroupName != "" {
		t.Fatalf("migrated task group = (%v, %q), want ungrouped", task.GroupID, task.GroupName)
	}

	var rawGroupID sql.NullString
	if err := st.db.QueryRowContext(ctx, `SELECT group_id FROM tasks WHERE id = ?`, taskID).Scan(&rawGroupID); err != nil {
		t.Fatal(err)
	}
	if rawGroupID.Valid {
		t.Fatalf("migrated raw group_id = %q, want NULL", rawGroupID.String)
	}

	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.TaskID != taskID || run.TaskName != "legacy-task" || run.TaskType != model.TaskTypeShell ||
		run.Trigger != model.TriggerSchedule || run.Status != model.RunSucceeded || run.Attempt != 1 ||
		!run.ScheduledAt.Equal(createdAt) || run.ExitCode == nil || *run.ExitCode != 0 ||
		string(run.ConfigSnapshot) != `{"task_id":"legacy-task-1","task_name":"legacy-task","task_type":"shell"}` ||
		run.LogPath != "runs/legacy-run-1.log" || run.LogSize != 12 ||
		run.AlertStatus != model.AlertStatusSent || !run.CreatedAt.Equal(createdAt) {
		t.Fatalf("preserved run = %+v", run)
	}

	var groupCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_groups`).Scan(&groupCount); err != nil {
		t.Fatal(err)
	}
	if groupCount != 0 {
		t.Fatalf("task_groups count = %d, want 0", groupCount)
	}
}

func TestTaskListFiltersByGroupAndReadsGroupName(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	g1 := newTestTaskGroup(t, "每日签到", "签到")
	if err := st.CreateTaskGroup(ctx, g1); err != nil {
		t.Fatal(err)
	}
	g2 := newTestTaskGroup(t, "运维", "")
	g2.CreatedAt = g1.CreatedAt.Add(time.Second)
	g2.UpdatedAt = g2.CreatedAt
	if err := st.CreateTaskGroup(ctx, g2); err != nil {
		t.Fatal(err)
	}

	next := time.Now().UTC().Truncate(time.Millisecond).Add(time.Minute)
	first := newTestTask(t, next)
	first.Name = "first-task"
	g1ID := g1.ID
	first.GroupID = &g1ID
	if err := st.CreateTask(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := newTestTask(t, next)
	second.Name = "second-task"
	g2ID := g2.ID
	second.GroupID = &g2ID
	if err := st.CreateTask(ctx, second); err != nil {
		t.Fatal(err)
	}
	third := newTestTask(t, next)
	third.Name = "third-task"
	if err := st.CreateTask(ctx, third); err != nil {
		t.Fatal(err)
	}

	gotFirst, err := st.GetTask(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotFirst.GroupID == nil || *gotFirst.GroupID != g1.ID || gotFirst.GroupName != g1.Name {
		t.Fatalf("first task group = (%v, %q), want (%q, %q)", gotFirst.GroupID, gotFirst.GroupName, g1.ID, g1.Name)
	}
	gotThird, err := st.GetTask(ctx, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotThird.GroupID != nil || gotThird.GroupName != "" {
		t.Fatalf("ungrouped task = (%v, %q), want ungrouped", gotThird.GroupID, gotThird.GroupName)
	}

	page, err := st.ListTasks(ctx, TaskFilter{GroupID: g1.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != first.ID ||
		page.Items[0].GroupName != g1.Name || page.Items[0].GroupID == nil || *page.Items[0].GroupID != g1.ID {
		t.Fatalf("filter g1 = %+v", page)
	}

	page, err = st.ListTasks(ctx, TaskFilter{GroupID: "none", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != third.ID || page.Items[0].GroupID != nil {
		t.Fatalf("filter none = %+v", page)
	}

	page, err = st.ListTasks(ctx, TaskFilter{GroupID: "missing-id", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("filter missing = %+v", page)
	}

	page, err = st.ListTasks(ctx, TaskFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatalf("unfiltered list = %+v", page)
	}

	gotFirst.GroupID = nil
	gotFirst.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, gotFirst, gotFirst.Revision, gotFirst.NextRunAt, "", gotFirst.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	gotFirst, err = st.GetTask(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotFirst.GroupID != nil || gotFirst.GroupName != "" {
		t.Fatalf("cleared task group = (%v, %q), want ungrouped", gotFirst.GroupID, gotFirst.GroupName)
	}
	page, err = st.ListTasks(ctx, TaskFilter{GroupID: "none", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("ungrouped after clearing = %d, want 2", page.Total)
	}

	renamed := *g2
	renamed.Name = "基础运维"
	renamed.UpdatedAt = g2.UpdatedAt.Add(time.Second)
	if err := st.UpdateTaskGroup(ctx, &renamed); err != nil {
		t.Fatal(err)
	}
	gotSecond, err := st.GetTask(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSecond.GroupName != renamed.Name {
		t.Fatalf("second task group name = %q, want %q", gotSecond.GroupName, renamed.Name)
	}
	page, err = st.ListTasks(ctx, TaskFilter{GroupID: g2.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Items[0].GroupName != renamed.Name {
		t.Fatalf("filter renamed group = %+v", page)
	}
}

func TestNullStringPointerTreatsBlankValuesAsNull(t *testing.T) {
	empty := ""
	blank := " \t\n "
	groupID := "group-id"
	for _, tc := range []struct {
		name  string
		value *string
		want  any
	}{
		{"nil", nil, nil},
		{"empty", &empty, nil},
		{"whitespace", &blank, nil},
		{"non-empty", &groupID, groupID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nullStringPointer(tc.value); got != tc.want {
				t.Fatalf("nullStringPointer = %#v, want %#v", got, tc.want)
			}
		})
	}
}

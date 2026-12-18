package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tickd/internal/executor"
	"tickd/internal/model"
	"tickd/internal/store"
)

func writeCheckinPlugin(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "v2ex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "v2ex",
		"name": "V2EX",
		"description": "test plugin",
		"entry": "checkin.py",
		"args": ["--json"],
		"timeout_seconds": 10,
		"schedule": {"cron": "30 9,10 * * *", "timezone": "Asia/Shanghai"},
		"fields": [
			{"key": "V2EX_COOKIE", "label": "Cookie", "type": "textarea", "required": true, "secret": true}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinCatalogSaveAndMaskSecret(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	views, warnings, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || len(views) != 1 || views[0].PluginID != "v2ex" || views[0].Configured {
		t.Fatalf("catalog = %+v warnings=%v", views, warnings)
	}

	view, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "A2=abc; PB3_SESSION=def",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !view.Configured || view.TaskID == "" || view.Values["V2EX_COOKIE"] != "***" {
		t.Fatalf("saved view = %+v", view)
	}
	if view.Schedule.Cron != "30 9,10 * * *" || view.Schedule.Timezone != "Asia/Shanghai" {
		t.Fatalf("schedule = %+v", view.Schedule)
	}

	task, err := svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.Name != "checkin-v2ex" || task.Type != model.TaskTypeShell {
		t.Fatalf("task = %+v", task)
	}
	parsed, err := executor.ParseConfig(model.TaskTypeShell, task.Config)
	if err != nil {
		t.Fatal(err)
	}
	shell := parsed.(executor.ShellConfig)
	if shell.Env["V2EX_COOKIE"] != "A2=abc; PB3_SESSION=def" {
		t.Fatalf("env = %+v", shell.Env)
	}
	if !strings.Contains(shell.Command, "checkin.py") || !strings.Contains(shell.Command, "--json") {
		t.Fatalf("command = %q", shell.Command)
	}
	if shell.Workdir != "" {
		t.Fatalf("checkin task workdir = %q, want default per-task directory", shell.Workdir)
	}
	if task.Idempotent != true || task.ConcurrencyPolicy != model.ConcurrencyForbid {
		t.Fatalf("task defaults = %+v", task)
	}
	if task.MisfirePolicy != model.MisfireRunOnce {
		t.Fatalf("misfire policy = %s", task.MisfirePolicy)
	}

	// Empty secret input preserves the existing credential.
	updated, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Values["V2EX_COOKIE"] != "***" {
		t.Fatalf("masked value = %q", updated.Values["V2EX_COOKIE"])
	}
	task, err = svc.GetTask(ctx, updated.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = executor.ParseConfig(model.TaskTypeShell, task.Config)
	shell = parsed.(executor.ShellConfig)
	if shell.Env["V2EX_COOKIE"] != "A2=abc; PB3_SESSION=def" {
		t.Fatalf("secret was overwritten: %+v", shell.Env)
	}
}

func TestCheckinSaveValidation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	if _, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{}}); err == nil {
		t.Fatal("expected missing required field to fail")
	}
	if _, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"UNKNOWN": "x",
	}}); err == nil {
		t.Fatal("expected unknown field to fail")
	}
	if _, err := svc.SaveCheckin(ctx, "missing", CheckinSaveInput{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing plugin error = %v", err)
	}
}

func TestRunCheckin(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	if _, err := svc.RunCheckin(ctx, "v2ex"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unconfigured run error = %v", err)
	}
	if _, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie",
	}}); err != nil {
		t.Fatal(err)
	}
	run, err := svc.RunCheckin(ctx, "v2ex")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != model.RunQueued || run.TaskName != "checkin-v2ex" {
		t.Fatalf("run = %+v", run)
	}
}

func TestCheckinCatalogSkipsBrokenPlugins(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	badDir := filepath.Join(root, "bad")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.cfg.CheckinDir = root

	views, warnings, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].PluginID != "v2ex" || len(warnings) != 1 {
		t.Fatalf("catalog = %+v warnings=%v", views, warnings)
	}
	if _, err := svc.SaveCheckin(ctx, "bad", CheckinSaveInput{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("broken plugin save error = %v", err)
	}
}

func TestCheckinTaskMappingSurvivesRename(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	view, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie",
	}})
	if err != nil {
		t.Fatal(err)
	}
	newName := "renamed-checkin-task"
	if _, err := svc.UpdateTask(ctx, view.TaskID, UpdateTaskInput{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	views, _, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || !views[0].Configured || views[0].TaskID != view.TaskID {
		t.Fatalf("catalog after rename = %+v", views)
	}
}

func TestCheckinDeleteTaskRemovesMapping(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	view, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, view.TaskID); err != nil {
		t.Fatal(err)
	}
	views, _, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Configured || views[0].TaskID != "" {
		t.Fatalf("catalog after delete = %+v", views)
	}
	if _, err := svc.RunCheckin(ctx, "v2ex"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("run after delete error = %v", err)
	}
}

func TestCheckinDoesNotOverwriteExistingTaskName(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	existing := shellTaskInput()
	existing.Name = "checkin-v2ex"
	if _, err := svc.CreateTask(ctx, existing); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie",
	}}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("save with task name collision error = %v", err)
	}
	views, _, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Configured {
		t.Fatalf("catalog after collision = %+v", views)
	}
}

func writeCheckinFilePlugin(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "filecheck")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "filecheck",
		"name": "File Check",
		"description": "file secret test",
		"entry": "checkin.py",
		"timeout_seconds": 10,
		"schedule": {"cron": "0 9 * * *"},
		"fields": [
			{"key": "SECRET", "label": "Secret", "type": "textarea", "required": true, "secret": true, "file": true}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinFileSecretIsNotInTaskConfig(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinFilePlugin(t, root)
	svc.cfg.CheckinDir = root

	view, err := svc.SaveCheckin(ctx, "filecheck", CheckinSaveInput{Values: map[string]string{
		"SECRET": "cookie-value",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if view.Values["SECRET"] != "***" {
		t.Fatalf("masked value = %q", view.Values["SECRET"])
	}
	task, err := svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(task.Config), "cookie-value") {
		t.Fatalf("secret leaked into task config: %s", task.Config)
	}
	parsed, err := executor.ParseConfig(model.TaskTypeShell, task.Config)
	if err != nil {
		t.Fatal(err)
	}
	shell := parsed.(executor.ShellConfig)
	secretPath := shell.Env["SECRET_FILE"]
	if secretPath == "" || shell.Env["SECRET"] != "" {
		t.Fatalf("task env = %+v", shell.Env)
	}
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret mode = %o", info.Mode().Perm())
	}
	content, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "cookie-value" {
		t.Fatalf("secret content = %q", content)
	}
	run, err := svc.TriggerTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(run.ConfigSnapshot), "cookie-value") {
		t.Fatalf("secret leaked into run snapshot: %s", run.ConfigSnapshot)
	}

	// Empty input preserves the file, a new value replaces it.
	if _, err := svc.SaveCheckin(ctx, "filecheck", CheckinSaveInput{Values: map[string]string{
		"SECRET": "",
	}}); err != nil {
		t.Fatal(err)
	}
	content, _ = os.ReadFile(secretPath)
	if string(content) != "cookie-value" {
		t.Fatalf("secret content after empty save = %q", content)
	}
	if _, err := svc.SaveCheckin(ctx, "filecheck", CheckinSaveInput{Values: map[string]string{
		"SECRET": "new-cookie-value",
	}}); err != nil {
		t.Fatal(err)
	}
	task, err = svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = executor.ParseConfig(model.TaskTypeShell, task.Config)
	shell = parsed.(executor.ShellConfig)
	newSecretPath := shell.Env["SECRET_FILE"]
	if newSecretPath == "" || newSecretPath == secretPath {
		t.Fatalf("expected a new versioned secret path, old=%q new=%q", secretPath, newSecretPath)
	}
	content, _ = os.ReadFile(newSecretPath)
	if string(content) != "new-cookie-value" {
		t.Fatalf("secret content after replace = %q", content)
	}
	if _, err := os.Stat(secretPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old secret file should be removed, stat err=%v", err)
	}
}

func TestCheckinSecretCleanedWhenTaskCreationFails(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinFilePlugin(t, root)
	svc.cfg.CheckinDir = root

	if _, err := svc.CreateTask(ctx, CreateTaskInput{
		Name: "checkin-filecheck",
		Type: model.TaskTypeShell,
		Schedule: ScheduleInput{
			Kind:     model.ScheduleCron,
			Cron:     "0 9 * * *",
			Timezone: "UTC",
		},
		Config: []byte(`{"command":"true"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveCheckin(ctx, "filecheck", CheckinSaveInput{Values: map[string]string{
		"SECRET": "new-cookie-value",
	}}); err == nil {
		t.Fatal("expected task name collision to fail")
	}
	entries, err := os.ReadDir(filepath.Join(root, ".secrets", "filecheck"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("staged secret files should be cleaned up, got %d entries", len(entries))
	}
}

func TestCheckinViewUsesTaskSchedule(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root
	view, err := svc.SaveCheckin(ctx, "v2ex", CheckinSaveInput{Values: map[string]string{
		"V2EX_COOKIE": "cookie",
	}})
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.GetTask(ctx, view.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.CronExpr != "30 9,10 * * *" || task.Timezone != "Asia/Shanghai" {
		t.Fatalf("task schedule = %+v", task)
	}
}

func writeTypedCheckinPlugin(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "typed")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('{}')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "typed",
		"name": "Typed Check",
		"description": "typed fields test",
		"entry": "checkin.py",
		"timeout_seconds": 10,
		"schedule": {"cron": "0 9 * * *", "timezone": "UTC"},
		"fields": [
			{
				"key": "MODE", "label": "Mode", "type": "select", "default": "a",
				"options": [
					{"value": "a", "label": "A"},
					{"value": "b", "label": "B"}
				]
			},
			{"key": "ENABLED", "label": "Enabled", "type": "checkbox", "default": "true"},
			{"key": "NOTE", "label": "Note", "default": "hello"},
			{
				"key": "OPTIONAL_MODE", "label": "Optional mode", "type": "select",
				"options": [
					{"value": "x", "label": "X"},
					{"value": "y", "label": "Y"}
				]
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinTypedFieldsCatalogAndSave(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeTypedCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	views, warnings, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 || len(views) != 1 || len(views[0].Fields) != 4 {
		t.Fatalf("catalog = %+v warnings=%v", views, warnings)
	}
	fields := views[0].Fields
	if fields[0].Type != "select" || fields[0].Default != "a" || len(fields[0].Options) != 2 ||
		fields[0].Options[0].Value != "a" || fields[0].Options[1].Label != "B" {
		t.Fatalf("select field = %+v", fields[0])
	}
	if fields[1].Type != "checkbox" || fields[1].Default != "true" {
		t.Fatalf("checkbox field = %+v", fields[1])
	}
	if fields[2].Default != "hello" {
		t.Fatalf("text field = %+v", fields[2])
	}
	if fields[3].Default != "" || len(fields[3].Options) != 2 {
		t.Fatalf("optional select field = %+v", fields[3])
	}

	view, err := svc.SaveCheckin(ctx, "typed", CheckinSaveInput{Values: map[string]string{
		"MODE":          "b",
		"ENABLED":       "false",
		"NOTE":          "custom",
		"OPTIONAL_MODE": "x",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if view.Values["MODE"] != "b" || view.Values["ENABLED"] != "false" ||
		view.Values["NOTE"] != "custom" || view.Values["OPTIONAL_MODE"] != "x" {
		t.Fatalf("saved values = %+v", view.Values)
	}
	env := checkinTaskEnv(t, svc, view.TaskID)
	if env["MODE"] != "b" || env["ENABLED"] != "false" || env["NOTE"] != "custom" || env["OPTIONAL_MODE"] != "x" {
		t.Fatalf("saved env = %+v", env)
	}

	// Empty/missing values fall back to manifest defaults.
	view, err = svc.SaveCheckin(ctx, "typed", CheckinSaveInput{Values: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	env = checkinTaskEnv(t, svc, view.TaskID)
	if env["MODE"] != "a" || env["ENABLED"] != "true" || env["NOTE"] != "hello" {
		t.Fatalf("default env = %+v", env)
	}
	if _, ok := env["OPTIONAL_MODE"]; ok {
		t.Fatalf("optional select without default should stay empty: %+v", env)
	}
}

func checkinTaskEnv(t *testing.T, svc *Service, taskID string) map[string]string {
	t.Helper()
	task, err := svc.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := executor.ParseConfig(task.Type, task.Config)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.(executor.ShellConfig).Env
}

func TestCheckinTypedFieldValidation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeTypedCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	_, err := svc.SaveCheckin(ctx, "typed", CheckinSaveInput{Values: map[string]string{
		"MODE": "invalid",
	}})
	requireInvalidField(t, err, "values.MODE")
	_, err = svc.SaveCheckin(ctx, "typed", CheckinSaveInput{Values: map[string]string{
		"ENABLED": "yes",
	}})
	requireInvalidField(t, err, "values.ENABLED")
	views, _, err := svc.CheckinCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Configured {
		t.Fatalf("invalid save should not configure plugin: %+v", views)
	}
}

func writeRequiredTypedCheckinPlugin(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "required-typed")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('{}')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "required-typed",
		"name": "Required Typed Check",
		"entry": "checkin.py",
		"timeout_seconds": 10,
		"schedule": {"cron": "0 9 * * *", "timezone": "UTC"},
		"fields": [
			{"key": "REQ_FLAG", "label": "Required flag", "type": "checkbox", "required": true},
			{
				"key": "REQ_MODE", "label": "Required mode", "type": "select", "required": true,
				"options": [{"value": "a", "label": "A"}, {"value": "b", "label": "B"}]
			},
			{"key": "OPT_FLAG", "label": "Optional flag", "type": "checkbox"}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinTypedRequiredAndCheckboxDefaults(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	root := t.TempDir()
	writeRequiredTypedCheckinPlugin(t, root)
	svc.cfg.CheckinDir = root

	_, err := svc.SaveCheckin(ctx, "required-typed", CheckinSaveInput{Values: map[string]string{}})
	requireInvalidField(t, err, "values.REQ_FLAG")
	_, err = svc.SaveCheckin(ctx, "required-typed", CheckinSaveInput{Values: map[string]string{
		"REQ_FLAG": "false",
		"REQ_MODE": "a",
	}})
	requireInvalidField(t, err, "values.REQ_FLAG")
	_, err = svc.SaveCheckin(ctx, "required-typed", CheckinSaveInput{Values: map[string]string{
		"REQ_FLAG": "true",
	}})
	requireInvalidField(t, err, "values.REQ_MODE")

	view, err := svc.SaveCheckin(ctx, "required-typed", CheckinSaveInput{Values: map[string]string{
		"REQ_FLAG": "TRUE",
		"REQ_MODE": "b",
	}})
	if err != nil {
		t.Fatal(err)
	}
	env := checkinTaskEnv(t, svc, view.TaskID)
	if env["REQ_FLAG"] != "true" || env["REQ_MODE"] != "b" || env["OPT_FLAG"] != "false" {
		t.Fatalf("required typed env = %+v", env)
	}
}

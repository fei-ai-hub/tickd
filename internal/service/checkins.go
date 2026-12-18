package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tickd/internal/checkin"
	"tickd/internal/executor"
	"tickd/internal/model"
	"tickd/internal/store"
)

// CheckinFieldOption is one selectable option for a select field.
type CheckinFieldOption struct {
	Value string
	Label string
}

// CheckinField is one custom input exposed by a check-in plugin.
type CheckinField struct {
	Key         string
	Label       string
	Type        string
	Placeholder string
	Help        string
	Required    bool
	Secret      bool
	File        bool
	Default     string
	Options     []CheckinFieldOption
}

// CheckinSchedule is the effective schedule of a check-in task.
type CheckinSchedule struct {
	Kind            string
	Cron            string
	IntervalSeconds int
	Timezone        string
}

// CheckinLastRun is a compact view of the latest run for a check-in site.
type CheckinLastRun struct {
	ID           string
	Status       string
	Trigger      string
	CreatedAt    time.Time
	FinishedAt   *time.Time
	DurationMS   int64
	Error        string
	Reason       string
	LogAvailable bool
}

// CheckinView is one configured or configurable check-in site.
type CheckinView struct {
	PluginID    string
	Name        string
	Description string
	Fields      []CheckinField
	Configured  bool
	TaskID      string
	Enabled     bool
	Paused      bool
	NextRunAt   *time.Time
	Schedule    CheckinSchedule
	Values      map[string]string
	LastRun     *CheckinLastRun
}

// CheckinSaveInput is the user-supplied custom input for a check-in site.
type CheckinSaveInput struct {
	Values map[string]string
}

// CheckinCatalog returns all discovered check-in plugins and their current
// task configuration. Plugin files are read from TICKD_CHECKIN_DIR on every
// call so adding a plugin does not require an API restart. Invalid plugin
// directories are skipped and returned as warnings so one broken plugin does
// not hide the rest of the page.
func (s *Service) CheckinCatalog(ctx context.Context) ([]CheckinView, []string, error) {
	plugins, warnings, err := checkin.LoadLenient(s.cfg.CheckinDir)
	if err != nil {
		return nil, nil, err
	}
	s.logCheckinWarnings(warnings)
	views := make([]CheckinView, 0, len(plugins))
	for _, plugin := range plugins {
		task, err := s.checkinTask(ctx, plugin.ID)
		if err != nil {
			return nil, warnings, err
		}
		view, err := s.checkinView(ctx, plugin, task)
		if err != nil {
			s.logger.Warn("checkin view skipped", "plugin", plugin.ID, "error", err)
			warnings = append(warnings, fmt.Sprintf("%s: %v", plugin.ID, err))
			continue
		}
		views = append(views, view)
	}
	return views, warnings, nil
}

func (s *Service) logCheckinWarnings(warnings []string) {
	for _, warning := range warnings {
		s.logger.Warn("checkin plugin skipped", "error", warning)
	}
}

// checkinTask resolves the generated task through the stable plugin-to-task
// mapping. A mapping whose task was deleted is removed automatically.
func (s *Service) checkinTask(ctx context.Context, pluginID string) (*model.Task, error) {
	site, err := s.store.GetCheckinSite(ctx, pluginID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load checkin mapping %s: %w", pluginID, err)
	}
	task, err := s.store.GetTask(ctx, site.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		if err := s.store.DeleteCheckinSiteIfTask(ctx, pluginID, site.TaskID); err != nil {
			return nil, fmt.Errorf("remove stale checkin mapping %s: %w", pluginID, err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load checkin task %s: %w", pluginID, err)
	}
	return task, nil
}

// SaveCheckin creates or updates the task behind a check-in plugin. Secret
// fields are preserved when the caller sends an empty value or "***".
func (s *Service) SaveCheckin(ctx context.Context, pluginID string, input CheckinSaveInput) (*CheckinView, error) {
	plugins, warnings, err := checkin.LoadLenient(s.cfg.CheckinDir)
	if err != nil {
		return nil, err
	}
	s.logCheckinWarnings(warnings)
	plugin, ok := checkin.Find(plugins, pluginID)
	if !ok {
		return nil, store.ErrNotFound
	}

	allowed := make(map[string]struct{}, len(plugin.Fields))
	for _, field := range plugin.Fields {
		allowed[field.Key] = struct{}{}
	}
	for key := range input.Values {
		if _, ok := allowed[key]; !ok {
			return nil, invalid("values."+key, "unknown check-in field")
		}
	}

	task, err := s.checkinTask(ctx, plugin.ID)
	if err != nil {
		return nil, err
	}

	existingEnv := map[string]string{}
	if task != nil {
		parsed, err := executor.ParseConfig(task.Type, task.Config)
		if err != nil {
			return nil, fmt.Errorf("parse checkin task config: %w", err)
		}
		shell, ok := parsed.(executor.ShellConfig)
		if !ok {
			return nil, invalid("task", "check-in task must be a shell task")
		}
		for key, value := range shell.Env {
			existingEnv[key] = value
		}
	}

	env := make(map[string]string, len(plugin.Fields))
	type pendingSecret struct {
		fieldKey string
		value    string
	}
	pending := make([]pendingSecret, 0, len(plugin.Fields))
	fileEnv := make(map[string]string, len(plugin.Fields))
	oldFilePaths := make(map[string]string, len(plugin.Fields))

	for _, field := range plugin.Fields {
		value := strings.TrimSpace(input.Values[field.Key])
		if field.File {
			existingPath := existingEnv[field.Key+"_FILE"]
			if value == "" || value == "***" {
				exists := false
				if existingPath != "" {
					var statErr error
					exists, statErr = checkinSecretExists(existingPath)
					if statErr != nil {
						return nil, statErr
					}
				}
				if !exists || !s.checkinSecretPathValid(plugin.ID, existingPath) {
					if field.Required {
						return nil, invalid("values."+field.Key, field.Label+" is required")
					}
					continue
				}
				fileEnv[field.Key] = existingPath
				continue
			}
			pending = append(pending, pendingSecret{fieldKey: field.Key, value: value})
			if existingPath != "" {
				oldFilePaths[field.Key] = existingPath
			}
			continue
		}
		if field.Secret && (value == "" || value == "***") {
			value = existingEnv[field.Key]
		}
		switch field.Type {
		case "checkbox":
			if value == "" {
				value = field.Default
			}
			if value == "" {
				value = "false"
			}
			value = strings.ToLower(value)
			if value != "true" && value != "false" {
				return nil, invalid("values."+field.Key, field.Label+" must be true or false")
			}
			if field.Required && value != "true" {
				return nil, invalid("values."+field.Key, field.Label+" is required")
			}
		case "select":
			if value == "" {
				value = field.Default
			}
			if value != "" {
				valid := false
				for _, option := range field.Options {
					if option.Value == value {
						valid = true
						break
					}
				}
				if !valid {
					return nil, invalid("values."+field.Key, field.Label+" must be one of the allowed options")
				}
			}
			if field.Required && value == "" {
				return nil, invalid("values."+field.Key, field.Label+" is required")
			}
		default:
			if value == "" {
				value = field.Default
			}
			if field.Required && value == "" {
				return nil, invalid("values."+field.Key, field.Label+" is required")
			}
		}
		if value != "" {
			env[field.Key] = value
		}
	}

	writtenSecrets := make([]string, 0, len(pending))
	cleanupSecrets := func() {
		for _, path := range writtenSecrets {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.logger.Warn("remove staged checkin secret", "plugin", plugin.ID, "path", path, "error", err)
			}
		}
	}
	for _, item := range pending {
		path, err := s.writeCheckinSecret(plugin.ID, item.fieldKey, item.value)
		if err != nil {
			cleanupSecrets()
			return nil, fmt.Errorf("write checkin secret %s: %w", item.fieldKey, err)
		}
		writtenSecrets = append(writtenSecrets, path)
		fileEnv[item.fieldKey] = path
	}
	for fieldKey, path := range fileEnv {
		env[fieldKey+"_FILE"] = path
	}

	configJSON, err := json.Marshal(executor.ShellConfig{
		Command: plugin.Command(),
		Shell:   "/bin/sh",
		Env:     env,
	})
	if err != nil {
		cleanupSecrets()
		return nil, fmt.Errorf("marshal checkin config: %w", err)
	}
	rawConfig := json.RawMessage(configJSON)
	description := plugin.Name + " 每日签到"
	timeout := plugin.TimeoutSeconds

	if task == nil {
		now := s.clock.Now().UTC()
		idempotent := true
		concurrency := model.ConcurrencyForbid
		misfire := model.MisfireRunOnce
		created, err := s.buildTask(CreateTaskInput{
			Name:        checkinTaskName(plugin.ID),
			Description: description,
			Type:        model.TaskTypeShell,
			Schedule: ScheduleInput{
				Kind:     model.ScheduleCron,
				Cron:     plugin.Schedule.Cron,
				Timezone: plugin.Schedule.Timezone,
			},
			Config:            rawConfig,
			TimeoutSeconds:    &timeout,
			ConcurrencyPolicy: &concurrency,
			MisfirePolicy:     &misfire,
			Idempotent:        &idempotent,
		}, now)
		if err != nil {
			cleanupSecrets()
			return nil, err
		}
		if err := s.store.CreateTaskWithCheckinSite(ctx, created, &model.CheckinSite{
			PluginID:  plugin.ID,
			TaskID:    created.ID,
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			cleanupSecrets()
			return nil, fmt.Errorf("create checkin task: %w", err)
		}
		task = created
		s.logger.Info("task created", "task_id", task.ID, "name", task.Name, "type", task.Type)
		s.wakeDispatcher()
	} else {
		task, err = s.UpdateTask(ctx, task.ID, UpdateTaskInput{
			Description:    &description,
			Config:         &rawConfig,
			TimeoutSeconds: &timeout,
		})
		if err != nil {
			cleanupSecrets()
			return nil, err
		}
	}

	for fieldKey, oldPath := range oldFilePaths {
		newPath := fileEnv[fieldKey]
		if oldPath == "" || oldPath == newPath || !s.checkinSecretPathValid(plugin.ID, oldPath) {
			continue
		}
		if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logger.Warn("remove replaced checkin secret", "plugin", plugin.ID, "key", fieldKey, "error", err)
		}
	}

	s.logger.Info("checkin saved", "plugin", plugin.ID, "task_id", task.ID)
	view, err := s.checkinView(ctx, plugin, task)
	if err != nil {
		return nil, err
	}
	return &view, nil
}

// RunCheckin triggers the configured task for a check-in plugin.
func (s *Service) RunCheckin(ctx context.Context, pluginID string) (*model.TaskRun, error) {
	plugins, warnings, err := checkin.LoadLenient(s.cfg.CheckinDir)
	if err != nil {
		return nil, err
	}
	s.logCheckinWarnings(warnings)
	if _, ok := checkin.Find(plugins, pluginID); !ok {
		return nil, store.ErrNotFound
	}
	task, err := s.checkinTask(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, store.ErrNotFound
	}
	return s.TriggerTask(ctx, task.ID)
}

func (s *Service) checkinView(ctx context.Context, plugin checkin.Plugin, task *model.Task) (CheckinView, error) {
	view := CheckinView{
		PluginID:    plugin.ID,
		Name:        plugin.Name,
		Description: plugin.Description,
		Fields:      make([]CheckinField, 0, len(plugin.Fields)),
		Values:      make(map[string]string, len(plugin.Fields)),
		Schedule: CheckinSchedule{
			Kind:     string(model.ScheduleCron),
			Cron:     plugin.Schedule.Cron,
			Timezone: plugin.Schedule.Timezone,
		},
	}
	for _, field := range plugin.Fields {
		options := make([]CheckinFieldOption, 0, len(field.Options))
		for _, option := range field.Options {
			options = append(options, CheckinFieldOption{Value: option.Value, Label: option.Label})
		}
		view.Fields = append(view.Fields, CheckinField{
			Key:         field.Key,
			Label:       field.Label,
			Type:        field.Type,
			Placeholder: field.Placeholder,
			Help:        field.Help,
			Required:    field.Required,
			Secret:      field.Secret,
			File:        field.File,
			Default:     field.Default,
			Options:     options,
		})
	}
	if task == nil {
		return view, nil
	}

	view.Configured = true
	view.TaskID = task.ID
	view.Enabled = task.Enabled
	view.Paused = task.Paused
	view.NextRunAt = task.NextRunAt
	view.Schedule = CheckinSchedule{
		Kind:            string(task.ScheduleKind),
		Cron:            task.CronExpr,
		IntervalSeconds: task.IntervalSeconds,
		Timezone:        task.Timezone,
	}

	parsed, err := executor.ParseConfig(task.Type, task.Config)
	if err != nil {
		return CheckinView{}, fmt.Errorf("parse checkin task config: %w", err)
	}
	shell, ok := parsed.(executor.ShellConfig)
	if !ok {
		return CheckinView{}, errors.New("checkin task config is not a shell config")
	}
	for _, field := range plugin.Fields {
		if field.File {
			path := shell.Env[field.Key+"_FILE"]
			if !s.checkinSecretPathValid(plugin.ID, path) {
				continue
			}
			exists, err := checkinSecretExists(path)
			if err != nil {
				return CheckinView{}, err
			}
			if exists {
				view.Values[field.Key] = "***"
			}
			continue
		}
		value := shell.Env[field.Key]
		if field.Secret && value != "" {
			value = "***"
		}
		view.Values[field.Key] = value
	}

	run, err := s.store.LatestRunForTask(ctx, task.ID)
	if err != nil {
		return CheckinView{}, fmt.Errorf("load checkin run: %w", err)
	}
	if run != nil {
		view.LastRun = &CheckinLastRun{
			ID:           run.ID,
			Status:       string(run.Status),
			Trigger:      string(run.Trigger),
			CreatedAt:    run.CreatedAt,
			FinishedAt:   run.FinishedAt,
			DurationMS:   run.DurationMS,
			Error:        run.Error,
			Reason:       run.Reason,
			LogAvailable: run.LogPath != "",
		}
	}
	return view, nil
}

func checkinTaskName(pluginID string) string {
	return "checkin-" + pluginID
}

func (s *Service) checkinSecretDir(pluginID string) string {
	return filepath.Join(s.cfg.CheckinDir, ".secrets", pluginID)
}

func (s *Service) checkinSecretPathValid(pluginID, path string) bool {
	if path == "" {
		return false
	}
	dir, err := filepath.Abs(s.checkinSecretDir(pluginID))
	if err != nil {
		return false
	}
	full, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(dir, full)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkinSecretExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat secret file: %w", err)
	}
	return info.Mode().IsRegular() && info.Size() > 0, nil
}

// writeCheckinSecret creates a new uniquely named secret file and returns its
// path. The caller must remove it if the surrounding task update fails.
func (s *Service) writeCheckinSecret(pluginID, key, value string) (string, error) {
	dir := s.checkinSecretDir(pluginID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create secret directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("restrict secret directory: %w", err)
	}
	file, err := os.CreateTemp(dir, key+".")
	if err != nil {
		return "", fmt.Errorf("create secret file: %w", err)
	}
	path := file.Name()
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(path)
	}
	if err := file.Chmod(0o600); err != nil {
		cleanup()
		return "", fmt.Errorf("restrict secret file: %w", err)
	}
	if _, err := file.WriteString(value); err != nil {
		cleanup()
		return "", fmt.Errorf("write secret file: %w", err)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync secret file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close secret file: %w", err)
	}
	return path, nil
}

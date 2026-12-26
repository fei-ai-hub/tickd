package httpapi

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"tickd/internal/model"
)

type scheduleRequest struct {
	Kind            string `json:"kind"`
	Cron            string `json:"cron,omitempty"`
	IntervalSeconds *int   `json:"interval_seconds,omitempty"`
	RunAt           string `json:"run_at,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
}

type createTaskRequest struct {
	Name                string          `json:"name"`
	Description         string          `json:"description,omitempty"`
	GroupID             nullableString  `json:"group_id"`
	Type                string          `json:"type"`
	Schedule            scheduleRequest `json:"schedule"`
	Config              json.RawMessage `json:"config"`
	TimeoutSeconds      *int            `json:"timeout_seconds,omitempty"`
	MaxAttempts         *int            `json:"max_attempts,omitempty"`
	RetryBackoffSeconds *int            `json:"retry_backoff_seconds,omitempty"`
	JitterSeconds       *int            `json:"jitter_seconds,omitempty"`
	ConcurrencyPolicy   *string         `json:"concurrency_policy,omitempty"`
	MisfirePolicy       *string         `json:"misfire_policy,omitempty"`
	Idempotent          *bool           `json:"idempotent,omitempty"`
	AlertEnabled        *bool           `json:"alert_enabled,omitempty"`
	AlertOnSuccess      *bool           `json:"alert_on_success,omitempty"`
}

type patchTaskRequest struct {
	Name                *string          `json:"name,omitempty"`
	Description         *string          `json:"description,omitempty"`
	GroupID             nullableString   `json:"group_id"`
	Type                *string          `json:"type,omitempty"`
	Schedule            *scheduleRequest `json:"schedule,omitempty"`
	Config              *json.RawMessage `json:"config,omitempty"`
	TimeoutSeconds      *int             `json:"timeout_seconds,omitempty"`
	MaxAttempts         *int             `json:"max_attempts,omitempty"`
	RetryBackoffSeconds *int             `json:"retry_backoff_seconds,omitempty"`
	JitterSeconds       *int             `json:"jitter_seconds,omitempty"`
	ConcurrencyPolicy   *string          `json:"concurrency_policy,omitempty"`
	MisfirePolicy       *string          `json:"misfire_policy,omitempty"`
	Idempotent          *bool            `json:"idempotent,omitempty"`
	Enabled             *bool            `json:"enabled,omitempty"`
	AlertEnabled        *bool            `json:"alert_enabled,omitempty"`
	AlertOnSuccess      *bool            `json:"alert_on_success,omitempty"`
}

// nullableString distinguishes an omitted optional JSON field from an explicit
// null or string value. Set is true whenever the field appears in the request.
type nullableString struct {
	Set   bool
	Value *string
}

func (n *nullableString) UnmarshalJSON(data []byte) error {
	n.Set = true
	if strings.TrimSpace(string(data)) == "null" {
		n.Value = nil
		return nil
	}
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	n.Value = &value
	return nil
}

type taskGroupRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type patchTaskGroupRequest struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

type taskGroupDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	TaskCount   int    `json:"task_count"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type taskGroupListResponse struct {
	Items []taskGroupDTO `json:"items"`
}

type taskGroupWithTasksDTO struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	TaskCount   int       `json:"task_count"`
	CreatedAt   string    `json:"created_at"`
	UpdatedAt   string    `json:"updated_at"`
	Tasks       []taskDTO `json:"tasks"`
}

type ungroupedTasksDTO struct {
	TaskCount int       `json:"task_count"`
	Tasks     []taskDTO `json:"tasks"`
}

type groupedTaskListResponse struct {
	Groups    []taskGroupWithTasksDTO `json:"groups"`
	Ungrouped ungroupedTasksDTO       `json:"ungrouped"`
	Total     int                     `json:"total"`
}

type scheduleDTO struct {
	Kind            string  `json:"kind"`
	Cron            string  `json:"cron,omitempty"`
	IntervalSeconds *int    `json:"interval_seconds,omitempty"`
	RunAt           *string `json:"run_at,omitempty"`
	Timezone        string  `json:"timezone,omitempty"`
}

type taskDTO struct {
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	Description         string          `json:"description"`
	GroupID             *string         `json:"group_id"`
	GroupName           string          `json:"group_name"`
	Type                model.TaskType  `json:"type"`
	Schedule            scheduleDTO     `json:"schedule"`
	Config              json.RawMessage `json:"config,omitempty"`
	Enabled             bool            `json:"enabled"`
	Paused              bool            `json:"paused"`
	Revision            int64           `json:"revision"`
	NextRunAt           *string         `json:"next_run_at"`
	TimeoutSeconds      int             `json:"timeout_seconds"`
	MaxAttempts         int             `json:"max_attempts"`
	RetryBackoffSeconds int             `json:"retry_backoff_seconds"`
	JitterSeconds       int             `json:"jitter_seconds"`
	ConcurrencyPolicy   string          `json:"concurrency_policy"`
	MisfirePolicy       string          `json:"misfire_policy"`
	Idempotent          bool            `json:"idempotent"`
	AlertEnabled        bool            `json:"alert_enabled"`
	AlertOnSuccess      bool            `json:"alert_on_success"`
	CreatedAt           string          `json:"created_at"`
	UpdatedAt           string          `json:"updated_at"`
}

type taskListResponse struct {
	Items    []taskDTO `json:"items"`
	Page     int       `json:"page"`
	PageSize int       `json:"page_size"`
	Total    int       `json:"total"`
}

type runAlertDeliveryDTO struct {
	Target    string `json:"target"`
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

type runDTO struct {
	ID              string                `json:"id"`
	TaskID          string                `json:"task_id"`
	TaskName        string                `json:"task_name"`
	TaskType        string                `json:"task_type"`
	Trigger         string                `json:"trigger"`
	Status          string                `json:"status"`
	AlertStatus     string                `json:"alert_status"`
	AlertDeliveries []runAlertDeliveryDTO `json:"alert_deliveries,omitempty"`
	Attempt         int                   `json:"attempt"`
	RetryOfRunID    *string               `json:"retry_of_run_id,omitempty"`
	ScheduledAt     string                `json:"scheduled_at"`
	StartedAt       *string               `json:"started_at,omitempty"`
	FinishedAt      *string               `json:"finished_at,omitempty"`
	DurationMS      int64                 `json:"duration_ms"`
	ExitCode        *int                  `json:"exit_code,omitempty"`
	HTTPStatus      *int                  `json:"http_status,omitempty"`
	Error           string                `json:"error,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	Misfire         bool                  `json:"misfire"`
	LogAvailable    bool                  `json:"log_available"`
	LogSize         int64                 `json:"log_size"`
	LogTruncated    bool                  `json:"log_truncated"`
	CreatedAt       string                `json:"created_at"`
}

type runListResponse struct {
	Items    []runDTO `json:"items"`
	Page     int      `json:"page"`
	PageSize int      `json:"page_size"`
	Total    int      `json:"total"`
}

type runSummaryDTO struct {
	Total         int   `json:"total"`
	Running       int   `json:"running"`
	Succeeded     int   `json:"succeeded"`
	Failed        int   `json:"failed"`
	AlertAbnormal int   `json:"alert_abnormal"`
	AvgDurationMS int64 `json:"avg_duration_ms"`
}

type runIDResponse struct {
	RunID  string `json:"run_id"`
	Status string `json:"status,omitempty"`
}

func taskToDTO(task *model.Task) taskDTO {
	dto := taskDTO{
		ID:                  task.ID,
		Name:                task.Name,
		Description:         task.Description,
		GroupID:             task.GroupID,
		GroupName:           task.GroupName,
		Type:                task.Type,
		Config:              task.Config,
		Enabled:             task.Enabled,
		Paused:              task.Paused,
		Revision:            task.Revision,
		NextRunAt:           formatTimePtr(task.NextRunAt),
		TimeoutSeconds:      task.TimeoutSeconds,
		MaxAttempts:         task.MaxAttempts,
		RetryBackoffSeconds: task.RetryBackoffSeconds,
		JitterSeconds:       task.JitterSeconds,
		ConcurrencyPolicy:   string(task.ConcurrencyPolicy),
		MisfirePolicy:       string(task.MisfirePolicy),
		Idempotent:          task.Idempotent,
		AlertEnabled:        task.AlertEnabled,
		AlertOnSuccess:      task.AlertOnSuccess,
		CreatedAt:           formatTime(task.CreatedAt),
		UpdatedAt:           formatTime(task.UpdatedAt),
		Schedule: scheduleDTO{
			Kind:     string(task.ScheduleKind),
			Cron:     task.CronExpr,
			RunAt:    formatTimePtr(task.RunAt),
			Timezone: task.Timezone,
		},
	}
	if task.ScheduleKind == model.ScheduleInterval {
		seconds := task.IntervalSeconds
		dto.Schedule.IntervalSeconds = &seconds
	}
	return dto
}

// taskSummaryToDTO is used by list endpoints. Task configs can be large (an
// HTTP body may approach 1 MiB), and the UI polls the list every few seconds,
// so config is only returned by the detail endpoint.
func taskSummaryToDTO(task *model.Task) taskDTO {
	dto := taskToDTO(task)
	dto.Config = nil
	return dto
}

// taskToDTOForRole hides literal secrets from the operator role. Operator
// sessions are allowed to inspect task settings, but config values are where
// users tend to paste tokens; shell env values and sensitive HTTP headers are
// masked while the rest of the config stays readable.
func taskToDTOForRole(task *model.Task, role string) taskDTO {
	dto := taskToDTO(task)
	if role != authScopeAdmin {
		dto.Config = redactTaskConfig(task.Type, dto.Config)
	}
	return dto
}

var sensitiveHeaderTokens = []string{
	"authorization", "cookie", "api-key", "apikey", "auth", "key",
	"auth-token", "access-token", "refresh-token", "access-key",
	"secret", "password", "token",
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "***"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func redactTaskConfig(taskType model.TaskType, raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return json.RawMessage(`{"redacted":true}`)
	}
	switch taskType {
	case model.TaskTypeShell:
		if _, ok := cfg["command"]; ok {
			cfg["command"] = "***"
		}
		if env, ok := cfg["env"].(map[string]any); ok {
			for key := range env {
				env[key] = "***"
			}
		}
	case model.TaskTypeHTTP:
		if rawURL, ok := cfg["url"].(string); ok {
			cfg["url"] = redactURL(rawURL)
		}
		if _, ok := cfg["body"]; ok {
			cfg["body"] = "***"
		}
		if headers, ok := cfg["headers"].(map[string]any); ok {
			for key := range headers {
				if sensitiveHeader(key) {
					headers[key] = "***"
				}
			}
		}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return json.RawMessage(`{"redacted":true}`)
	}
	return data
}

func sensitiveHeader(name string) bool {
	lower := strings.ToLower(name)
	for _, token := range sensitiveHeaderTokens {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func runAlertDeliveryToDTO(d model.RunAlertDelivery) runAlertDeliveryDTO {
	return runAlertDeliveryDTO{
		Target:    d.Target,
		Status:    string(d.Status),
		Error:     d.Error,
		UpdatedAt: formatTime(d.UpdatedAt),
	}
}

func runToDTO(run *model.TaskRun) runDTO {
	return runDTO{
		ID:           run.ID,
		TaskID:       run.TaskID,
		TaskName:     run.TaskName,
		TaskType:     string(run.TaskType),
		Trigger:      string(run.Trigger),
		Status:       string(run.Status),
		AlertStatus:  string(run.AlertStatus),
		Attempt:      run.Attempt,
		RetryOfRunID: run.RetryOfRunID,
		ScheduledAt:  formatTime(run.ScheduledAt),
		StartedAt:    formatTimePtr(run.StartedAt),
		FinishedAt:   formatTimePtr(run.FinishedAt),
		DurationMS:   run.DurationMS,
		ExitCode:     run.ExitCode,
		HTTPStatus:   run.HTTPStatus,
		Error:        run.Error,
		Reason:       run.Reason,
		Misfire:      run.Misfire,
		LogAvailable: run.LogPath != "",
		LogSize:      run.LogSize,
		LogTruncated: run.LogTruncated,
		CreatedAt:    formatTime(run.CreatedAt),
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	value := formatTime(*t)
	return &value
}

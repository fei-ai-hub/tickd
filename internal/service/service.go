package service

import (
	"encoding/json"
	"log/slog"
	"time"

	"tickd/internal/alert"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/failurepool"
	"tickd/internal/metrics"
	"tickd/internal/model"
	"tickd/internal/runstate"
	"tickd/internal/store"
)

// Service implements task and run business logic.
type Service struct {
	store         *store.SQLiteStore
	cfg           config.Config
	clock         clock.Clock
	logger        *slog.Logger
	metrics       *metrics.Metrics
	state         *runstate.Manager
	alerts        *alert.Dispatcher
	failureSigner *failurepool.ActionSigner
	wake          func()
}

// SetFailureActionSigner installs the HMAC signer used for failure action
// confirmation links.
func (s *Service) SetFailureActionSigner(signer *failurepool.ActionSigner) {
	s.failureSigner = signer
}

// New creates a Service.
func New(st *store.SQLiteStore, cfg config.Config, clk clock.Clock, logger *slog.Logger,
	m *metrics.Metrics, state *runstate.Manager, alerts *alert.Dispatcher) *Service {
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if state == nil {
		state = runstate.New()
	}
	return &Service{
		store: st, cfg: cfg, clock: clk, logger: logger, metrics: m, state: state, alerts: alerts,
	}
}

// SetWake installs the function used to wake the dispatcher.
func (s *Service) SetWake(wake func()) { s.wake = wake }

func (s *Service) wakeDispatcher() {
	if s.wake != nil {
		s.wake()
	}
}

// ValidationError is a user-facing validation failure.
type ValidationError struct {
	Field   string
	Message string
	Code    string
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message, Code: "invalid_request"}
}

func invalidSchedule(field, message string) error {
	return &ValidationError{Field: field, Message: message, Code: "invalid_schedule"}
}

// ScheduleInput is a schedule supplied through the API.
type ScheduleInput struct {
	Kind            model.ScheduleKind
	Cron            string
	IntervalSeconds int
	RunAt           *time.Time
	Timezone        string
}

// CreateTaskInput is the complete task definition supplied on creation.
type CreateTaskInput struct {
	Name                string
	Description         string
	Type                model.TaskType
	Schedule            ScheduleInput
	Config              json.RawMessage
	TimeoutSeconds      *int
	MaxAttempts         *int
	RetryBackoffSeconds *int
	JitterSeconds       *int
	ConcurrencyPolicy   *model.ConcurrencyPolicy
	MisfirePolicy       *model.MisfirePolicy
	Idempotent          *bool
	AlertEnabled        *bool
	AlertOnSuccess      *bool
	GroupID             *string
}

// UpdateTaskInput contains optional task updates. A nil field is unchanged.
type UpdateTaskInput struct {
	Name                *string
	Description         *string
	Type                *model.TaskType
	Schedule            *ScheduleInput
	Config              *json.RawMessage
	TimeoutSeconds      *int
	MaxAttempts         *int
	RetryBackoffSeconds *int
	JitterSeconds       *int
	ConcurrencyPolicy   *model.ConcurrencyPolicy
	MisfirePolicy       *model.MisfirePolicy
	Idempotent          *bool
	AlertEnabled        *bool
	AlertOnSuccess      *bool
	Enabled             *bool
	// GroupIDSet distinguishes leaving group membership unchanged from clearing
	// or assigning it: false ignores GroupID and keeps membership unchanged; true
	// with a nil GroupID clears membership; true with a non-nil GroupID trims and
	// assigns it (empty or whitespace-only also clears, otherwise the group must
	// exist).
	GroupID    *string
	GroupIDSet bool
}

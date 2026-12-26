package model

import "time"

// FailurePoolState is the handling state of a task's current failure.
type FailurePoolState string

const (
	FailurePoolOpen     FailurePoolState = "open"
	FailurePoolIgnored  FailurePoolState = "ignored"
	FailurePoolHandled  FailurePoolState = "handled"
	FailurePoolResolved FailurePoolState = "resolved"
)

// FailurePoolAction identifies a state change recorded for audit.
type FailurePoolAction string

const (
	FailurePoolActionIgnored      FailurePoolAction = "ignored"
	FailurePoolActionHandled      FailurePoolAction = "handled"
	FailurePoolActionRestored     FailurePoolAction = "restored"
	FailurePoolActionAutoResolved FailurePoolAction = "auto_resolved"
	FailurePoolActionReopened     FailurePoolAction = "reopened"
)

// FailureDigestStatus is the delivery state for a local digest date.
type FailureDigestStatus string

const (
	FailureDigestSending      FailureDigestStatus = "sending"
	FailureDigestSent         FailureDigestStatus = "sent"
	FailureDigestFailed       FailureDigestStatus = "failed"
	FailureDigestSkipped      FailureDigestStatus = "skipped"
	FailureDigestUnconfigured FailureDigestStatus = "unconfigured"
)

// FailurePoolItem is the persisted snapshot of a task's current failure.
type FailurePoolItem struct {
	ID             string
	TaskID         string
	TaskName       string
	TaskType       TaskType
	GroupID        *string
	GroupName      string
	LatestRunID    *string
	Status         RunStatus
	ErrorSummary   string
	FailureCount   int
	FirstFailedAt  time.Time
	LastFailedAt   time.Time
	State          FailurePoolState
	StateChangedAt time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// FailureDigestRun records whether the daily digest was evaluated for a local
// date, providing idempotency across restarts.
type FailureDigestRun struct {
	DigestDate string
	Status     FailureDigestStatus
	TaskCount  int
	Error      string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

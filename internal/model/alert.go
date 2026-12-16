package model

import "time"

// AlertStatus is the aggregate alert delivery status persisted on a run.
type AlertStatus string

const (
	AlertStatusNone         AlertStatus = ""
	AlertStatusDisabled     AlertStatus = "disabled"
	AlertStatusUnconfigured AlertStatus = "unconfigured"
	AlertStatusPending      AlertStatus = "pending"
	AlertStatusSent         AlertStatus = "sent"
	AlertStatusPartial      AlertStatus = "partial"
	AlertStatusFailed       AlertStatus = "failed"
	AlertStatusDropped      AlertStatus = "dropped"
)

// AlertDeliveryStatus is the delivery outcome for one alert target.
type AlertDeliveryStatus string

const (
	AlertDeliverySuccess AlertDeliveryStatus = "success"
	AlertDeliveryFailed  AlertDeliveryStatus = "failed"
	AlertDeliveryDropped AlertDeliveryStatus = "dropped"
)

// RunAlertDelivery records the per-target alert delivery outcome for a run.
type RunAlertDelivery struct {
	RunID     string
	Target    string
	Status    AlertDeliveryStatus
	Error     string
	UpdatedAt time.Time
}

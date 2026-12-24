package model

import "time"

// AlertSettings stores the singleton alert delivery configuration. The
// NotifyHubSendKey field is plaintext in memory and encrypted at rest.
// Target channels are selected by notify-hub from the task route bound to the
// send key, so tickd does not persist channel selection.
type AlertSettings struct {
	NotifyHubEnabled        bool
	NotifyHubURL            string
	NotifyHubSendKey        string
	NotifyHubTimeoutSeconds int
	UpdatedAt               time.Time
}

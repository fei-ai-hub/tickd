package model

import "time"

// AlertSettings stores the singleton alert delivery configuration. The
// NotifyHubSendKey field is plaintext in memory and encrypted at rest.
type AlertSettings struct {
	NotifyHubEnabled        bool
	NotifyHubURL            string
	NotifyHubChannels       []string
	NotifyHubSendKey        string
	NotifyHubTimeoutSeconds int
	UpdatedAt               time.Time
}

// Package contract holds the shared teamhub types.
package contract

import "time"

// Event is a lifecycle event emitted by any service.
type Event struct {
	Type   string
	At     time.Time
	Detail map[string]string
}

// Message is one unit of notification traffic.
type Message struct {
	To     string
	Body   string
	Urgent bool
}

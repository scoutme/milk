// Package notify delivers order lifecycle notifications.
package notify

// Notifier receives order lifecycle events. Implementations
// must be safe for sequential use by the service.
type Notifier interface {
	OrderConfirmed(ref string)
	OrderRefunded(ref string)
}

// Recorder is a Notifier that keeps every delivered event in
// order. Wire a real delivery implementation in production.
type Recorder struct {
	Events []string
}

// OrderConfirmed records a confirmation event.
func (r *Recorder) OrderConfirmed(ref string) {
	r.Events = append(r.Events, "confirmed:"+ref)
}

// OrderRefunded records a refund event.
func (r *Recorder) OrderRefunded(ref string) {
	r.Events = append(r.Events, "refunded:"+ref)
}

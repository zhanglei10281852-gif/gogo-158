// Package notify abstracts outbound notifications so the application layer
// can alert the carrier and receiver ends of the chain without depending
// on a concrete transport. The default implementation records events in
// memory, which is enough for self-contained operation and for tests to
// assert who was told what.
package notify

import (
	"context"
	"sync"
)

// EventType enumerates the notifications the domain raises.
type EventType string

const (
	EventTemperatureDeviation EventType = "temperature_deviation"
	EventDeclarationRejected  EventType = "declaration_rejected"
	EventShipDelayed          EventType = "ship_delayed"
	EventReservationReleased  EventType = "reservation_released"
)

// Event is a single outbound notification.
type Event struct {
	Type       EventType
	VoyageID   string
	Container  string
	Recipients []string
	Message    string
}

// Notifier dispatches notifications. Implementations must be safe for
// concurrent use.
type Notifier interface {
	Notify(ctx context.Context, event Event) error
}

// RecordingNotifier stores every event in memory. It is the production
// default for this self-contained service and the fixture used by tests.
type RecordingNotifier struct {
	mu     sync.Mutex
	events []Event
}

// NewRecordingNotifier returns an empty recording notifier.
func NewRecordingNotifier() *RecordingNotifier {
	return &RecordingNotifier{}
}

// Notify records the event. The context is accepted for interface parity
// with future transport-backed implementations.
func (n *RecordingNotifier) Notify(_ context.Context, event Event) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, event)
	return nil
}

// Events returns a copy of the recorded events.
func (n *RecordingNotifier) Events() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Event, len(n.events))
	copy(out, n.events)
	return out
}

// Reset clears the recorded events.
func (n *RecordingNotifier) Reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = nil
}

package notify

import (
	"context"
	"sort"
	"testing"
)

// TestEventsHandedOutBelongToTheCaller covers the notification log. The log is
// the audit trail for who was told about a temperature deviation, a customs
// rejection or a released slot, and every reader of it does something to what it
// gets back: filters it down to one type, sorts it, keeps a snapshot to compare
// against later. None of that may reach the recorder.
func TestEventsHandedOutBelongToTheCaller(t *testing.T) {
	n := NewRecordingNotifier()
	order := []EventType{
		EventShipDelayed,
		EventTemperatureDeviation,
		EventDeclarationRejected,
		EventReservationReleased,
	}
	for i, kind := range order {
		event := Event{
			Type:       kind,
			VoyageID:   "v" + string(rune('1'+i)),
			Container:  "CONT-" + string(rune('A'+i)),
			Recipients: []string{"carrier-1"},
			Message:    "event " + string(rune('1'+i)),
		}
		if err := n.Notify(context.Background(), event); err != nil {
			t.Fatalf("notify %s: %v", kind, err)
		}
	}
	if got := len(n.Events()); got != len(order) {
		t.Fatalf("the log holds %d events, want %d", got, len(order))
	}

	reads := func() []EventType {
		out := make([]EventType, 0, len(order))
		for _, e := range n.Events() {
			out = append(out, e.Type)
		}
		return out
	}
	same := func(got []EventType) bool {
		if len(got) != len(order) {
			return false
		}
		for i := range order {
			if got[i] != order[i] {
				return false
			}
		}
		return true
	}

	// An auditor narrowing the log down to one kind of event filters in place.
	events := n.Events()
	kept := events[:0]
	for _, e := range events {
		if e.Type == EventTemperatureDeviation {
			kept = append(kept, e)
		}
	}
	if len(kept) != 1 || kept[0].Type != EventTemperatureDeviation {
		t.Fatalf("the filter kept %v", kept)
	}
	if !same(reads()) {
		t.Fatalf("filtering a copy of the log rewrote the log: %v, want %v", reads(), order)
	}

	// Writing into what was handed out does not reach the recorder.
	mine := n.Events()
	mine[0].Type = "rewritten"
	mine[0].Message = "rewritten"
	mine[0].VoyageID = "rewritten"
	if !same(reads()) {
		t.Fatalf("writing into the events changed the log: %v, want %v", reads(), order)
	}
	if got := n.Events()[0].Message; got != "event 1" {
		t.Fatalf("the first message reads %q", got)
	}

	// Sorting a snapshot leaves the recorded order alone.
	snapshot := n.Events()
	sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].Type < snapshot[j].Type })
	if !same(reads()) {
		t.Fatalf("sorting a snapshot reordered the log: %v, want %v", reads(), order)
	}

	// Two readers do not share one slice.
	one, two := n.Events(), n.Events()
	one[1].Container = "CONT-CHANGED"
	if two[1].Container == "CONT-CHANGED" {
		t.Fatalf("two readers share one slice")
	}

	// A snapshot stays readable across a reset, and the log really is emptied.
	held := n.Events()
	n.Reset()
	if got := len(n.Events()); got != 0 {
		t.Fatalf("the log holds %d events after a reset", got)
	}
	if len(held) != len(order) || held[0].Type != order[0] {
		t.Fatalf("the snapshot taken before the reset reads %v", held)
	}
	if err := n.Notify(context.Background(), Event{Type: EventShipDelayed, VoyageID: "v9"}); err != nil {
		t.Fatalf("notify after reset: %v", err)
	}
	if got := n.Events(); len(got) != 1 || got[0].VoyageID != "v9" {
		t.Fatalf("the log after the reset reads %v", got)
	}
}

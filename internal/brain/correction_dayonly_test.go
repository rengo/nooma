package brain

import (
	"testing"
	"time"

	"github.com/rengo/nooma/internal/core/classify"
	"github.com/rengo/nooma/internal/core/unit"
)

// TestAskedDayOnly_ReadsTheFieldTheReminderIsAbout: a bare date on the field an
// asked unit is not reminded about says nothing of its instant.
func TestAskedDayOnly_ReadsTheFieldTheReminderIsAbout(t *testing.T) {
	at := time.Date(2026, 10, 23, 11, 0, 0, 0, time.UTC)
	other := at.Add(24 * time.Hour)
	task := unit.Unit{Type: unit.TypeTask, RemindMe: true, DueAt: &at, EventAt: &other}
	event := unit.Unit{Type: unit.TypeEvent, RemindMe: true, DueAt: &other, EventAt: &at}
	dueOnly := classify.Classification{DueAt: &at, DueAtDayOnly: true, EventAt: &other}
	eventOnly := classify.Classification{EventAt: &at, EventAtDayOnly: true, DueAt: &other}
	for name, tc := range map[string]struct {
		u    unit.Unit
		c    classify.Classification
		want bool
	}{
		"a task reads due_at":              {task, dueOnly, true},
		"a task ignores event_at":          {task, eventOnly, false},
		"an event reads event_at":          {event, eventOnly, true},
		"an event ignores due_at":          {event, dueOnly, false},
		"a bare date of a field not given": {task, classify.Classification{EventAtDayOnly: true}, false},
	} {
		if got := askedDayOnly(tc.u, tc.c); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

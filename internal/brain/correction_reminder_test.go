package brain

import (
	"testing"
	"time"

	"github.com/rengo/nooma/internal/core/prospection"
)

// TestAskedRing_NothingLeftSaysWhy: an asked unit whose follow arms no reminder
// is a Ring that names why, so the reply can say there is none; an instant behind
// or too close is the plan's own reason, and a plan with none, which is every lead
// behind with no at-once from a correction, reads as leads behind.
//
// Mutation: return nil for a follow that arms nothing and each row fails.
func TestAskedRing_NothingLeftSaysWhy(t *testing.T) {
	now := time.Date(2026, 10, 16, 10, 50, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		plan prospection.Plan
		want prospection.Refusal
	}{
		"past":         {prospection.Plan{What: prospection.ArmNothing, Why: prospection.RefusalAlreadyPast}, prospection.RefusalAlreadyPast},
		"too late":     {prospection.Plan{What: prospection.ArmNothing, Why: prospection.RefusalTooLate}, prospection.RefusalTooLate},
		"leads behind": {prospection.Plan{What: prospection.ArmNothing}, prospection.RefusalLeadsBehind},
	} {
		t.Run(name, func(t *testing.T) {
			got := askedRing(prospection.Following{Plans: []prospection.Plan{tc.plan}}, nil, true, now)
			if got == nil || got.None != tc.want || !got.Event {
				t.Errorf("ring = %+v, want one with nothing left because %q", got, tc.want)
			}
		})
	}
	// A plan that arms something unasked says no asked ring, as before.
	if got := askedRing(prospection.Following{Plans: []prospection.Plan{{What: prospection.ArmTrigger, FireAt: now}}}, nil, false, now); got != nil {
		t.Errorf("ring = %+v, want nil for a follow that arms no asked reminder", got)
	}
}

// TestDayReminderAt_IsTheConfiguredHourOnTheDaysOwnDate: the instant a day alone's
// reminder has gone by is its local day at the configured date-only hour, whatever
// zone the instant was written in.
//
// Mutation: ignore the minute, or read the day in UTC, and a row fails.
func TestDayReminderAt_IsTheConfiguredHourOnTheDaysOwnDate(t *testing.T) {
	zone := time.FixedZone("ART", -3*60*60)
	midnight := time.Date(2026, 10, 16, 0, 0, 0, 0, zone)            // 03:00 UTC, the same date
	lateEvening := time.Date(2026, 10, 16, 23, 30, 0, 0, zone).UTC() // 02:30 UTC on the 17th
	for name, tc := range map[string]struct {
		at   time.Time
		hour prospection.TimeOfDay
		want time.Time
	}{
		"the default hour":          {midnight, prospection.TimeOfDay{Hour: 9}, time.Date(2026, 10, 16, 9, 0, 0, 0, zone)},
		"a configured one":          {midnight, prospection.TimeOfDay{Hour: 13, Minute: 30}, time.Date(2026, 10, 16, 13, 30, 0, 0, zone)},
		"the local date, not UTC's": {lateEvening, prospection.TimeOfDay{Hour: 9}, time.Date(2026, 10, 16, 9, 0, 0, 0, zone)},
	} {
		t.Run(name, func(t *testing.T) {
			if got := dayReminderAt(tc.at, tc.hour, zone); !got.Equal(tc.want) {
				t.Errorf("dayReminderAt = %v, want %v", got, tc.want)
			}
		})
	}
}

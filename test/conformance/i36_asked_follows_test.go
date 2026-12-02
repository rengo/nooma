// Package conformance — see test/conformance/doc.go for the package contract.
package conformance

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/ports"
)

// correctAsked runs a correction of the unit id at now, the model reading the
// message as response, and fails unless it was applied.
func (v *i36Vault) correctAsked(t *testing.T, now time.Time, id, response string) {
	t.Helper()
	res := v.run(t, now, i28Case(t, "i36", "replayed", response), "i36", brain.CaptureInput{Text: "replayed", Channel: "chat", ReferentID: id})
	if res.Outcome != brain.OutcomeCorrected {
		t.Fatalf("correction = %+v, want %q", res, brain.OutcomeCorrected)
	}
}

// i36Correction is the model's reading of a correction that moves a task to due
// (an instant or a bare date).
func i36Correction(due string) string {
	return `{"type":"task","normalized_content":"Comprar café","weight":0.7,"decay_rate":0.03,"language":"es","due_at":"` + due + `","remind_request":false,"reminder_intent":"none","question_answer":"none"}`
}

func (v *i36Vault) armedRows(t *testing.T, unitID string) []ports.DueTrigger {
	t.Helper()
	rows, err := v.triggers.ArmedForUnit(context.Background(), unitID)
	if err != nil {
		t.Fatalf("ArmedForUnit: %v", err)
	}
	return rows
}

func (v *i36Vault) count(t *testing.T, action ports.DecisionAction) int {
	t.Helper()
	all, err := v.log.Since(context.Background(), time.Time{}, -1)
	if err != nil {
		t.Fatalf("Since: %v", err)
	}
	n := 0
	for _, d := range all {
		if d.Action == action {
			n++
		}
	}
	return n
}

// TestI36_AnAskedReminderFollowsItsInstant (D9): an asked task due 10:00 and
// armed for 09:45, corrected to 11:00, keeps the one row, moved to 10:45 with one
// correction.reminder.moved row. Nothing rings at 09:45, the old time, and the
// push at 10:45 is about 11:00.
func TestI36_AnAskedReminderFollowsItsInstant(t *testing.T) {
	v := newI36Vault()
	res := v.capture(t, i36Now, i36Recordings(t), "classify-task-remind-me-coffee", "recordame comprar café mañana a las 10")
	was := v.only(t)

	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-17T11:00:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || got[0].ID != was.ID || !got[0].FireAt.Equal(i36At(17, 10, 45)) || !got[0].Payload.About.Equal(i36At(17, 11, 0)) ||
		!got[0].Payload.Asked || !got[0].Payload.NightExempt || got[0].Payload.LeadMinutes != 15 {
		t.Fatalf("armed = %+v, want the same row at 10:45 about 11:00, asked and night-exempt", got)
	}
	if n := v.count(t, ports.ActionCorrectionReminderMoved); n != 1 {
		t.Errorf("correction.reminder.moved rows = %d, want 1", n)
	}
	if sent := reminders(v.pass(t, i36At(17, 9, 45))); len(sent) != 0 {
		t.Fatalf("at the old 09:45 sent %q, want nothing", sent)
	}
	if sent := reminders(v.pass(t, i36At(17, 10, 45))); len(sent) != 1 || !strings.Contains(sent[0], "11:00") {
		t.Fatalf("at 10:45 sent %q, want the one reminder about 11:00", sent)
	}
}

// TestI36_ADayCorrectionKeepsADayOnlyReminderAtTheDateOnlyHour (round 2, C3):
// "recordame el jueves", then "no, el viernes": Friday 09:00 and day-only, never
// Thursday 23:45 as a named midnight would give. A timed task corrected to a bare
// day is a day alone too.
func TestI36_ADayCorrectionKeepsADayOnlyReminderAtTheDateOnlyHour(t *testing.T) {
	for name, first := range map[string]string{
		"a day alone, moved to another day": "2026-10-22",
		"a named time, moved to a day":      "2026-10-22T10:00:00-03:00",
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", first, true, "es"))
			v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-23"))

			got := v.armedRows(t, res.UnitID)
			if len(got) != 1 || !got[0].FireAt.Equal(i36At(23, 9, 0)) || !got[0].Payload.DayOnly || got[0].Payload.LeadMinutes != 0 {
				t.Fatalf("armed = %+v, want one day-only row at Friday 09:00", got)
			}
		})
	}
}

// TestI29_FirstArmingOfAnAskedUnitMayBeAtOnce (D9, I29 amended): a request refused
// as past at capture has no trigger row at any status, so the correction that
// brings it ahead arms what the capture would have, at once when its lead is behind.
func TestI29_FirstArmingOfAnAskedUnitMayBeAtOnce(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-16T10:30:00-03:00", true, "es"))
	if n := v.triggers.Count(); n != 0 {
		t.Fatalf("a request for a past instant armed %d triggers", n)
	}

	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-16T10:51:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || !got[0].FireAt.Equal(i36Now) || !got[0].Payload.Asked || !got[0].Payload.About.Equal(i36At(16, 10, 51)) {
		t.Fatalf("armed = %+v, want one asked reminder at once about 10:51", got)
	}
	if n := v.count(t, ports.ActionCorrectionReminderArmed); n != 1 {
		t.Errorf("correction.reminder.armed rows = %d, want 1", n)
	}
}

// TestI29_SecondCorrectionNeverCreatesAtOnce (I29 kept): a unit that already had
// a reminder, corrected to an instant whose every lead is behind, ends with none:
// only a first arming rings at once.
func TestI29_SecondCorrectionNeverCreatesAtOnce(t *testing.T) {
	v := newI36Vault()
	res := v.capture(t, i36Now, i36Recordings(t), "classify-task-remind-me-coffee", "recordame comprar café mañana a las 10")

	v.correctAsked(t, i36At(17, 9, 50), res.UnitID, i36Correction("2026-10-17T10:03:00-03:00"))

	if got := v.armedRows(t, res.UnitID); len(got) != 0 {
		t.Errorf("armed = %+v, want none", got)
	}
	if n := v.triggers.Count(); n != 1 {
		t.Errorf("triggers = %d, want the one expired row and nothing created", n)
	}
}

// TestI36_UnaskedTaskDueAtEditMovesNothing: a task nobody asked about holds no
// reminder, and correcting its date arms none.
func TestI36_UnaskedTaskDueAtEditMovesNothing(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-17T10:00:00-03:00", false, "es"))
	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-17T11:00:00-03:00"))

	if n := v.triggers.Count(); n != 0 {
		t.Errorf("triggers = %d, want none", n)
	}
	if u := v.unit(t, res.UnitID); u.RemindMe || u.DueAt == nil || !u.DueAt.Equal(i36At(17, 11, 0)) {
		t.Errorf("unit = %+v, want it moved and still not asked", u)
	}
}

// TestI36_ADueDateMovedByAnyOtherPathIsNotRungAtItsOldTime (D9, the #343 seam): a
// task's due_at changed where no correction followed it makes its armed row stale
// (superseded), so the due scan does not push the old 09:45, and re-plans it to
// the unit's present instant.
func TestI36_ADueDateMovedByAnyOtherPathIsNotRungAtItsOldTime(t *testing.T) {
	v := newI36Vault()
	res := v.capture(t, i36Now, i36Recordings(t), "classify-task-remind-me-coffee", "recordame comprar café mañana a las 10")
	if err := v.units.UpdateDueAt(context.Background(), res.UnitID, i36At(17, 11, 0), i36Now); err != nil {
		t.Fatal(err)
	}

	if sent := reminders(v.pass(t, i36At(17, 9, 45))); len(sent) != 0 {
		t.Fatalf("at the old 09:45 sent %q, want nothing", sent)
	}
	if sent := reminders(v.pass(t, i36At(17, 10, 45))); len(sent) != 1 || !strings.Contains(sent[0], "11:00") {
		t.Fatalf("at 10:45 sent %q, want the one reminder about 11:00", sent)
	}
}

// TestI29_ACorrectionAfterTheReminderRangNeverRingsAtOnce: the row that rang is a
// reminder the unit had, at its status fired, so a later correction to an instant
// whose lead is behind does not ring a second time at once.
func TestI29_ACorrectionAfterTheReminderRangNeverRingsAtOnce(t *testing.T) {
	v := newI36Vault()
	res := v.capture(t, i36Now, i36Recordings(t), "classify-task-remind-me-coffee", "recordame comprar café mañana a las 10")
	if sent := reminders(v.pass(t, i36At(17, 9, 45))); len(sent) != 1 {
		t.Fatalf("at 09:45 sent %q, want the one reminder", sent)
	}

	v.correctAsked(t, i36At(17, 9, 50), res.UnitID, i36Correction("2026-10-17T10:03:00-03:00"))

	if got := v.armedRows(t, res.UnitID); len(got) != 0 {
		t.Errorf("armed = %+v, want none: the reminder already rang", got)
	}
}

// TestI36_AMidnightTimestampKeepsADayOnlyReminderADay (D9, review of #453): the
// model may write a bare day as a midnight timestamp; the unit's armed reminders
// say it is a day alone, so the correction keeps it one, on the same day or a
// changed one, never the night before at 23:45.
func TestI36_AMidnightTimestampKeepsADayOnlyReminderADay(t *testing.T) {
	for name, tc := range map[string]struct {
		due  string
		want time.Time
	}{
		"the same day":  {"2026-10-22T00:00:00-03:00", i36At(22, 9, 0)},
		"a changed day": {"2026-10-23T00:00:00-03:00", i36At(23, 9, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", "2026-10-22", true, "es"))
			v.correctAsked(t, i36Now, res.UnitID, i36Correction(tc.due))

			got := v.armedRows(t, res.UnitID)
			if len(got) != 1 || !got[0].FireAt.Equal(tc.want) || !got[0].Payload.DayOnly {
				t.Fatalf("armed = %+v, want one day-only row at %s", got, tc.want)
			}
		})
	}
	t.Run("a timed task corrected to midnight stays a timed one", func(t *testing.T) {
		v := newI36Vault()
		res := v.say(t, i36Now, i36Reading("task", "2026-10-22T10:00:00-03:00", true, "es"))
		v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-23T00:00:00-03:00"))
		if got := v.armedRows(t, res.UnitID); len(got) != 1 || !got[0].FireAt.Equal(i36At(22, 23, 45)) || got[0].Payload.DayOnly {
			t.Fatalf("armed = %+v, want the named midnight reminded at 23:45", got)
		}
	})
}

// TestI29_ARefusedRequestCorrectedAheadIsArmedAtItsLead: refused as past at
// 10:30, corrected to 12:00, it gets the one asked reminder at 11:45, not one at once.
func TestI29_ARefusedRequestCorrectedAheadIsArmedAtItsLead(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-16T10:30:00-03:00", true, "es"))
	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-16T12:00:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || !got[0].FireAt.Equal(i36At(16, 11, 45)) || !got[0].Payload.Asked || got[0].Payload.LeadMinutes != 15 {
		t.Fatalf("armed = %+v, want one asked reminder at 11:45", got)
	}
}

// TestI36_ADayAloneThatAlreadyRangKeepsItsDayWhenCorrected: the usual moment for
// "no, el viernes" is just after Thursday's 09:00 ring. The reminder that rang is
// no longer armed, but it says the unit is a day alone, so a midnight timestamp
// for Friday is Friday at 09:00, not Thursday at 23:45.
func TestI36_ADayAloneThatAlreadyRangKeepsItsDayWhenCorrected(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-22", true, "es"))
	if sent := reminders(v.pass(t, i36At(22, 9, 5))); len(sent) != 1 {
		t.Fatalf("at 09:05 sent %q, want Thursday's reminder", sent)
	}

	v.correctAsked(t, i36At(22, 9, 30), res.UnitID, i36Correction("2026-10-23T00:00:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || !got[0].FireAt.Equal(i36At(23, 9, 0)) || !got[0].Payload.DayOnly {
		t.Fatalf("armed = %+v, want one day-only row at Friday 09:00", got)
	}
}

// TestI36_ADayAloneCorrectedToANamedTimeIsATimedReminder: a day-only unit moved to
// 10:00 the next day rings at 09:45 as a timed one; only a midnight reads as a day.
func TestI36_ADayAloneCorrectedToANamedTimeIsATimedReminder(t *testing.T) {
	for name, ringFirst := range map[string]bool{"armed": false, "already rang": true} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", "2026-10-22", true, "es"))
			now := i36Now
			if ringFirst {
				v.pass(t, i36At(22, 9, 5))
				now = i36At(22, 9, 30)
			}
			v.correctAsked(t, now, res.UnitID, i36Correction("2026-10-23T10:00:00-03:00"))

			got := v.armedRows(t, res.UnitID)
			if len(got) != 1 || !got[0].FireAt.Equal(i36At(23, 9, 45)) || got[0].Payload.DayOnly || got[0].Payload.LeadMinutes != 15 {
				t.Fatalf("armed = %+v, want one timed row at 09:45", got)
			}
		})
	}
}

// TestI36_TheLatestReminderSaysWhetherAMidnightIsADay: a day alone that rang, moved
// to a named time, and then to a midnight is a timed reminder's midnight: the
// older day-only row does not make it a day again.
func TestI36_TheLatestReminderSaysWhetherAMidnightIsADay(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-22", true, "es"))
	v.pass(t, i36At(22, 9, 5))
	v.correctAsked(t, i36At(22, 9, 30), res.UnitID, i36Correction("2026-10-23T10:00:00-03:00"))
	v.correctAsked(t, i36At(22, 9, 31), res.UnitID, i36Correction("2026-10-24T00:00:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || !got[0].FireAt.Equal(i36At(23, 23, 45)) || got[0].Payload.DayOnly {
		t.Fatalf("armed = %+v, want the timed midnight reminded at 23:45", got)
	}
}

// TestI36_ArmedRemindersSayWhetherAMidnightIsADayBeforeAnOlderOneThatFiresLater
// (review of #453): the reminders the unit holds now outrank an expired one that
// would have fired after them. A Saturday day alone, a time today whose lead is
// behind (Saturday's row expires), a timed Tuesday (armed 09:45, before Saturday)
// and a Monday midnight: the unit's latest reminder is the timed one, so Monday's
// midnight is a time and rings at 23:45 on Sunday.
func TestI36_ArmedRemindersSayWhetherAMidnightIsADayBeforeAnOlderOneThatFiresLater(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-24", true, "es"))
	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-16T10:50:00-03:00"))
	if got := v.armedRows(t, res.UnitID); len(got) != 0 {
		t.Fatalf("armed = %+v, want none: a lead behind never rings at once", got)
	}
	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-20T10:00:00-03:00"))
	if got := v.armedRows(t, res.UnitID); len(got) != 1 || !got[0].FireAt.Equal(i36At(20, 9, 45)) {
		t.Fatalf("armed = %+v, want the timed row at 09:45", got)
	}

	v.correctAsked(t, i36Now, res.UnitID, i36Correction("2026-10-19T00:00:00-03:00"))

	got := v.armedRows(t, res.UnitID)
	if len(got) != 1 || !got[0].FireAt.Equal(i36At(18, 23, 45)) || got[0].Payload.DayOnly {
		t.Fatalf("armed = %+v, want the timed midnight reminded at 23:45", got)
	}
}

// TestI36_AUnitThatNeverHadAReminderReadsAMidnightAsATime (doc 02 §5 step 4, D9): a
// day alone is read from a midnight only when the unit's latest reminder says it
// was one, and a unit that never had a reminder has none to say so. A request
// refused at capture, then corrected with a midnight timestamp, is reminded at 23:45
// the evening before, as a named midnight is; a bare date is the way to a day alone.
func TestI36_AUnitThatNeverHadAReminderReadsAMidnightAsATime(t *testing.T) {
	for name, tc := range map[string]struct {
		first string
		now   time.Time
	}{
		"refused as past":              {"2026-10-16T10:30:00-03:00", i36Now},
		"a day alone refused too late": {"2026-10-16", i36At(16, 23, 54)},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, tc.now, i36Reading("task", tc.first, true, "es"))
			if n := v.triggers.Count(); n != 0 {
				t.Fatalf("the refused request armed %d triggers", n)
			}
			v.correctAsked(t, tc.now, res.UnitID, i36Correction("2026-10-20T00:00:00-03:00"))

			got := v.armedRows(t, res.UnitID)
			if len(got) != 1 || !got[0].FireAt.Equal(i36At(19, 23, 45)) || got[0].Payload.DayOnly {
				t.Fatalf("armed = %+v, want one timed row at 23:45 the evening before", got)
			}
		})
	}
}

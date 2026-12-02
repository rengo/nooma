// Package conformance — see test/conformance/doc.go for the package contract.
package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/channels"
	"github.com/rengo/nooma/internal/core/unit"
)

// i36Corrected runs a correction of the unit id at now, the model reading the
// message as a task due at due in language, and returns the reply the person gets.
func (v *i36Vault) i36Corrected(t *testing.T, now time.Time, id, due, language string) string {
	t.Helper()
	response := `{"type":"task","normalized_content":"Comprar café","weight":0.7,"decay_rate":0.03,"language":"` + language +
		`","due_at":"` + due + `","remind_request":false,"reminder_intent":"none","question_answer":"none"}`
	res := v.run(t, now, i28Case(t, "i36", "replayed", response), "i36", brain.CaptureInput{Text: "replayed", Channel: "chat", ReferentID: id})
	if res.Outcome != brain.OutcomeCorrected {
		t.Fatalf("correction = %+v, want %q", res, brain.OutcomeCorrected)
	}
	return channels.RenderReply(res)
}

// TestI36_ACorrectionSaysWhenTheAskedReminderNowRings (client ruling 2026-12-02):
// when a correction moves an asked reminder, or arms the one a refused request
// never had, the reply says when it will ring, after what moved, in the
// person's language: the hour alone on the day it is said, the day and hour
// on another, the day alone for a day, "right away" for one armed at once.
func TestI36_ACorrectionSaysWhenTheAskedReminderNowRings(t *testing.T) {
	for name, tc := range map[string]struct {
		first    string // the request the unit was captured with
		now      time.Time
		to       string // the correction
		language string
		want     string
	}{
		"a timed task moved the same day, Spanish": {
			"2026-10-16T12:00:00-03:00", i36Now, "2026-10-16T12:30:00-03:00", "es",
			"Listo, lo pasé para hoy a las 12:30. Te aviso a las 12:15.",
		},
		"a timed task moved the same day, English": {
			"2026-10-16T12:00:00-03:00", i36Now, "2026-10-16T12:30:00-03:00", "en",
			"Done, I moved it to today at 12:30. I'll remind you at 12:15.",
		},
		"a timed task moved to tomorrow, Spanish": {
			"2026-10-16T12:00:00-03:00", i36Now, "2026-10-17T11:00:00-03:00", "es",
			"Listo, lo pasé para mañana a las 11:00. Te aviso mañana a las 10:45.",
		},
		"a timed task moved to tomorrow, English": {
			"2026-10-16T12:00:00-03:00", i36Now, "2026-10-17T11:00:00-03:00", "en",
			"Done, I moved it to tomorrow at 11:00. I'll remind you tomorrow at 10:45.",
		},
		"a day alone moved to another day, Spanish": {
			"2026-10-22", i36Now, "2026-10-23", "es",
			"Listo, lo pasé para el viernes 23 de octubre. Te aviso el viernes 23 de octubre a las 9:00.",
		},
		"a day alone moved to another day, English": {
			"2026-10-22", i36Now, "2026-10-23", "en",
			"Done, I moved it to Friday 23 October. I'll remind you on Friday 23 October at 9:00.",
		},
		"a day alone moved to tomorrow": {
			"2026-10-22", i36Now, "2026-10-17", "es",
			"Listo, lo pasé para mañana. Te aviso mañana a las 9:00.",
		},
		"a request refused as past, armed at once, Spanish": {
			"2026-10-16T10:30:00-03:00", i36Now, "2026-10-16T10:51:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:51. Te aviso ahora mismo.",
		},
		"a request refused as past, armed at once, English": {
			"2026-10-16T10:30:00-03:00", i36Now, "2026-10-16T10:51:00-03:00", "en",
			"Done, I moved it to today at 10:51. I'll remind you right away.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", tc.first, true, tc.language))
			if got := v.i36Corrected(t, tc.now, res.UnitID, tc.to, tc.language); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI36_ACorrectionOfAnUnaskedTaskPromisesNoRing: nothing was armed, so the
// reply says what moved and nothing about a reminder.
func TestI36_ACorrectionOfAnUnaskedTaskPromisesNoRing(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-16T12:00:00-03:00", false, "es"))
	want := "Listo, lo pasé para hoy a las 12:30."
	if got := v.i36Corrected(t, i36Now, res.UnitID, "2026-10-16T12:30:00-03:00", "es"); got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

// TestI36_ACorrectionThatLeavesNoRingPromisesNone: moved to a time whose lead is
// behind, an asked reminder that had rung or been armed ends with no row, and the
// reply does not say when it rings.
func TestI36_ACorrectionThatLeavesNoRingPromisesNone(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-16T12:00:00-03:00", true, "es"))
	want := "Listo, lo pasé para hoy a las 10:50."
	if got := v.i36Corrected(t, i36Now, res.UnitID, "2026-10-16T10:50:00-03:00", "es"); got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

// TestI36_AMoveThatAlsoRemindsSaysWhenItRingsOnce: "es a las 23, recordámelo" on a
// meeting already asked moves its reminder in the correction and answers the
// remind-me too (ADR-0043 point 4). The reply names its rings once, as the
// remind-me names them, not once for each path.
func TestI36_AMoveThatAlsoRemindsSaysWhenItRingsOnce(t *testing.T) {
	f := newI40With(t, `{"type":"correction","normalized_content":"Tengo reunión con Juan el 2026-10-14 a las 23:00.",`+
		`"event_at":"2026-10-14T23:00:00-03:00","weight":0.7,"decay_rate":0.05,"language":"es","remind_request":true,"referent":"A"}`,
		func(u *unit.Unit) { u.RemindMe = true })

	got := channels.RenderReply(f.capture(t, "es a las 23, recordámelo"))

	if n := strings.Count(got, "Te aviso"); n != 1 {
		t.Errorf("reply = %q, names a reminder %d times, want once", got, n)
	}
}

// i36EventReading is the model's reading of an event at at (an RFC 3339 instant or
// a bare date) the person asked to be reminded of, in language.
func i36EventReading(at string, asked bool, language string) string {
	ask := "false"
	if asked {
		ask = "true"
	}
	return `{"type":"event","normalized_content":"Cena con Ana","title":"Cena con Ana","weight":0.7,"decay_rate":0.03,` +
		`"language":"` + language + `","event_at":"` + at + `","remind_request":` + ask + `,"reminder_intent":"none","question_answer":"none"}`
}

// i36EventCorrected is i36Corrected for an event moved to at.
func (v *i36Vault) i36EventCorrected(t *testing.T, now time.Time, id, at, language string) string {
	t.Helper()
	res := v.run(t, now, i28Case(t, "i36", "replayed", i36EventReading(at, false, language)), "i36",
		brain.CaptureInput{Text: "replayed", Channel: "chat", ReferentID: id})
	if res.Outcome != brain.OutcomeCorrected {
		t.Fatalf("correction = %+v, want %q", res, brain.OutcomeCorrected)
	}
	return channels.RenderReply(res)
}

// TestI36_ACorrectionOfAnAskedEventSaysEveryRingItNowHas: an asked event is armed
// with its leads beside the asked one, and the reply to its move names the whole
// armed set as the capture reply named it, never the asked ring alone as if the
// others were gone.
func TestI36_ACorrectionOfAnAskedEventSaysEveryRingItNowHas(t *testing.T) {
	for name, tc := range map[string]struct {
		first, to string
		language  string
		want      string
		rows      int
	}{
		"a timed event moved a day, Spanish": {
			"2026-10-22T20:00:00-03:00", "2026-10-23T20:00:00-03:00", "es",
			"Listo, lo pasé para el viernes 23 de octubre a las 20:00. Te aviso el día anterior, unas horas antes y 15 minutos antes.", 3,
		},
		"a timed event moved a day, English": {
			"2026-10-22T20:00:00-03:00", "2026-10-23T20:00:00-03:00", "en",
			"Done, I moved it to Friday 23 October at 20:00. I'll remind you the day before, a few hours before and 15 minutes before.", 3,
		},
		"a timed event moved on the told day": {
			"2026-10-16T22:00:00-03:00", "2026-10-16T21:00:00-03:00", "es",
			"Listo, lo pasé para hoy a las 21:00. Te aviso unas horas antes y 15 minutos antes.", 2,
		},
		"a day alone moved, Spanish": {
			"2026-10-22", "2026-10-23", "es",
			"Listo, lo pasé para el viernes 23 de octubre. Te aviso el día anterior y ese día a las 9:00.", 2,
		},
		"a day alone moved, English": {
			"2026-10-22", "2026-10-23", "en",
			"Done, I moved it to Friday 23 October. I'll remind you the day before and that day at 9:00.", 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36EventReading(tc.first, true, tc.language))
			if got := v.i36EventCorrected(t, i36Now, res.UnitID, tc.to, tc.language); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			if got := v.armedRows(t, res.UnitID); len(got) != tc.rows {
				t.Errorf("armed = %d rows, want %d: the reply names them all", len(got), tc.rows)
			}
		})
	}
}

// TestI36_AMoveThatSetsAnAskedEventsLeadsSaysItsRingsOnce: "es a las 23, avisame 15
// minutos antes" on a meeting already asked moves it and sets its leads. The one
// sentence names every ring the event now has, once, as the user named its leads.
func TestI36_AMoveThatSetsAnAskedEventsLeadsSaysItsRingsOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		leads string
		want  string
	}{
		"one lead the asked ring lands on": {"[15]", "Te aviso 15 minutos antes."},
		"a lead beside the asked ring":     {"[60]", "Te aviso 1 hora antes y ese día a las 22:45."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newI40With(t, `{"type":"correction","normalized_content":"Tengo reunión con Juan el 2026-10-14 a las 23:00.",`+
				`"event_at":"2026-10-14T23:00:00-03:00","reminder_leads_minutes":`+tc.leads+`,"weight":0.7,"decay_rate":0.05,"language":"es","referent":"A"}`,
				func(u *unit.Unit) { u.RemindMe = true })

			got := channels.RenderReply(f.capture(t, "es a las 23"))

			if want := "Listo, lo pasé para hoy a las 23:00. " + tc.want; got != want {
				t.Errorf("reply = %q, want %q", got, want)
			}
		})
	}
}

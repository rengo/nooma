// Package conformance — see test/conformance/doc.go for the package contract.
package conformance

import (
	"strings"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/channels"
	"github.com/rengo/nooma/internal/core/unit"
	"github.com/rengo/nooma/internal/ports"
	"github.com/rengo/nooma/test/support/memrepo"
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
// reply says what moved and nothing about a reminder, whether the new time is
// ahead, behind or too close for a lead (client ruling 2026-12-03: only an asked
// unit's reply says there is no reminder).
func TestI36_ACorrectionOfAnUnaskedTaskPromisesNoRing(t *testing.T) {
	for name, tc := range map[string]struct{ to, want string }{
		"ahead":       {"2026-10-16T12:30:00-03:00", "Listo, lo pasé para hoy a las 12:30."},
		"behind":      {"2026-10-16T10:30:00-03:00", "Listo, lo pasé para hoy a las 10:30."},
		"too close":   {"2026-10-16T10:51:00-03:00", "Listo, lo pasé para hoy a las 10:51."},
		"yesterday":   {"2026-10-15T09:00:00-03:00", "Listo, lo pasé para ayer a las 9:00."},
		"another day": {"2026-10-18T09:00:00-03:00", "Listo, lo pasé para pasado mañana a las 9:00."},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", "2026-10-16T12:00:00-03:00", false, "es"))
			if got := v.i36Corrected(t, i36Now, res.UnitID, tc.to, "es"); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI36_ACorrectionThatLeavesNoRingSaysSo (client ruling 2026-12-03): an asked
// reminder a correction leaves with no ring is not cancelled in silence. The reply
// says Nooma did not set one, as a capture's refusal says it, with the reason in
// the person's language, and never promises a ring beside it.
func TestI36_ACorrectionThatLeavesNoRingSaysSo(t *testing.T) {
	for name, tc := range map[string]struct {
		first    string // the request the unit was captured with, armed ahead
		to       string // the correction
		language string
		want     string
	}{
		"the corrected time is behind, Spanish": {
			"2026-10-16T12:00:00-03:00", "2026-10-16T10:30:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:30. Ya no te puedo avisar: esa hora ya pasó.",
		},
		"the corrected time is behind, English": {
			"2026-10-16T12:00:00-03:00", "2026-10-16T10:30:00-03:00", "en",
			"Done, I moved it to today at 10:30. I can't remind you anymore: that time has already passed.",
		},
		"the corrected time is yesterday, Spanish": {
			"2026-10-16T12:00:00-03:00", "2026-10-15T09:00:00-03:00", "es",
			"Listo, lo pasé para ayer a las 9:00. Ya no te puedo avisar: esa hora ya pasó.",
		},
		"a request refused as past, corrected to another past time": {
			"2026-10-16T10:20:00-03:00", "2026-10-16T10:30:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:30. No te puedo avisar: esa hora ya pasó.",
		},
		"a request refused as past, corrected to another past time, English": {
			"2026-10-16T10:20:00-03:00", "2026-10-16T10:30:00-03:00", "en",
			"Done, I moved it to today at 10:30. I can't remind you: that time has already passed.",
		},
		"every lead behind and nothing at once, Spanish": {
			"2026-10-16T12:00:00-03:00", "2026-10-16T10:51:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:51. Ya no te puedo avisar: queda muy poco tiempo para esa hora.",
		},
		"every lead behind and nothing at once, English": {
			"2026-10-16T12:00:00-03:00", "2026-10-16T10:51:00-03:00", "en",
			"Done, I moved it to today at 10:51. I can't remind you anymore: too little time is left before it.",
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", tc.first, true, tc.language))
			got := v.i36Corrected(t, i36Now, res.UnitID, tc.to, tc.language)
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "Te aviso") || strings.Contains(got, "I'll remind you") {
				t.Errorf("reply = %q promises a ring beside the sentence that says there is none", got)
			}
		})
	}
}

// TestI36_AnAskedEventOrADayLeftWithNoRingSaysSo: an asked event is armed with its
// leads beside the asked ring, and a correction that leaves it none says Nooma can no
// longer remind, never "right away"; a day alone whose reminder hour has gone by says
// that, since there is no clock time to be short of (client rulings 2026-12-03).
func TestI36_AnAskedEventOrADayLeftWithNoRingSaysSo(t *testing.T) {
	const evening = "2026-10-22T20:00:00-03:00"
	for name, tc := range map[string]struct{ first, to, language, want string }{
		"an event moved to a time past, Spanish": {evening, "2026-10-16T10:30:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:30. Ya no te puedo avisar: esa hora ya pasó."},
		"an event moved to a time past, English": {evening, "2026-10-16T10:30:00-03:00", "en",
			"Done, I moved it to today at 10:30. I can't remind you anymore: that time has already passed."},
		"an event with every lead behind, Spanish": {evening, "2026-10-16T10:51:00-03:00", "es",
			"Listo, lo pasé para hoy a las 10:51. Ya no te puedo avisar: queda muy poco tiempo para esa hora."},
		"an event with every lead behind, English": {evening, "2026-10-16T10:51:00-03:00", "en",
			"Done, I moved it to today at 10:51. I can't remind you anymore: too little time is left before it."},
		"an event's day alone moved to yesterday": {evening, "2026-10-15", "es",
			"Listo, lo pasé para ayer. Ya no te puedo avisar: esa hora ya pasó."},
		"an event's day alone moved to today after its hour, Spanish": {evening, "2026-10-16", "es",
			"Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"an event's day alone moved to today after its hour, English": {evening, "2026-10-16", "en",
			"Done, I moved it to today. I can't remind you anymore: today's reminder was at 9:00."},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36EventReading(tc.first, true, tc.language))
			got := v.i36EventCorrected(t, i36Now, res.UnitID, tc.to, tc.language)
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct{ first, to, language, want string }{
		"a day alone task moved to today after its hour, Spanish": {"2026-10-22", "2026-10-16", "es",
			"Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"a day alone task moved to today after its hour, English": {"2026-10-22", "2026-10-16", "en",
			"Done, I moved it to today. I can't remind you anymore: today's reminder was at 9:00."},
		"a day alone task moved to yesterday": {"2026-10-22", "2026-10-15", "es",
			"Listo, lo pasé para ayer. Ya no te puedo avisar: esa hora ya pasó."},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36Now, i36Reading("task", tc.first, true, tc.language))
			if got := v.i36Corrected(t, i36Now, res.UnitID, tc.to, tc.language); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI36_ADayAloneWhoseReminderHourWentByNamesThatHourAllDay: a day alone corrected
// to today after its reminder hour has no clock time to be short of, at any moment of
// the day: the reason is the hour it had, as configured, even in the last minutes of
// the day when the at-once margin is what keeps a capture from ringing (the margin
// is 7 minutes: 23:52 leaves 8, 23:55 leaves 5), for a task and for an event, and
// for a unit that never had a reminder.
func TestI36_ADayAloneWhoseReminderHourWentByNamesThatHourAllDay(t *testing.T) {
	const evening = "2026-10-22T20:00:00-03:00"
	thirteenThirty := ptr("13:30")
	for name, tc := range map[string]struct {
		now      time.Time
		hour     *string
		first    string // a task day alone when set, else the event
		language string
		want     string
	}{
		"a task, 14:50, the default hour":            {i36At(16, 14, 50), nil, "2026-10-22", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"a task, 14:50, a configured hour":           {i36At(16, 14, 50), thirteenThirty, "2026-10-22", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 13:30."},
		"an event, 14:50, a configured hour":         {i36At(16, 14, 50), thirteenThirty, "", "en", "Done, I moved it to today. I can't remind you anymore: today's reminder was at 13:30."},
		"a task, 23:52, an at-once ring dropped":     {i36At(16, 23, 52), nil, "2026-10-22", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"a task, 23:55, inside the at-once margin":   {i36At(16, 23, 55), nil, "2026-10-22", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"a task, 23:55, English":                     {i36At(16, 23, 55), nil, "2026-10-22", "en", "Done, I moved it to today. I can't remind you anymore: today's reminder was at 9:00."},
		"an event, 23:52":                            {i36At(16, 23, 52), nil, "", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"an event, 23:55, inside the at-once margin": {i36At(16, 23, 55), nil, "", "es", "Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		"an event, 23:55, a configured hour":         {i36At(16, 23, 55), thirteenThirty, "", "en", "Done, I moved it to today. I can't remind you anymore: today's reminder was at 13:30."},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			if tc.hour != nil {
				cfg := memrepo.NewConfig()
				cfg.SeedConfig(t, ports.VaultConfig{DateOnlyReminderAt: tc.hour})
				v.cfg = cfg
			}
			var got string
			if tc.first == "" {
				res := v.say(t, i36Now, i36EventReading(evening, true, tc.language))
				got = v.i36EventCorrected(t, tc.now, res.UnitID, "2026-10-16", tc.language)
			} else {
				res := v.say(t, i36Now, i36Reading("task", tc.first, true, tc.language))
				got = v.i36Corrected(t, tc.now, res.UnitID, "2026-10-16", tc.language)
			}
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI36_ADayAloneJustBeforeMidnightIsNotToldItNeverHadAReminder: a request refused
// as past, corrected to today as a day alone in the last minutes of the day, has no
// reminder to have lost: it is told "I can't remind you", with the hour the day's reminder
// had. Earlier in the day the same correction arms it at once, and a ring still ahead
// at its hour is said as ever.
func TestI36_ADayAloneJustBeforeMidnightIsNotToldItNeverHadAReminder(t *testing.T) {
	for name, tc := range map[string]struct {
		now      time.Time
		language string
		want     string
	}{
		"23:56, Spanish":                      {i36At(16, 23, 56), "es", "Listo, lo pasé para hoy. No te puedo avisar: el aviso de hoy era a las 9:00."},
		"23:56, English":                      {i36At(16, 23, 56), "en", "Done, I moved it to today. I can't remind you: today's reminder was at 9:00."},
		"09:00 sharp, the hour is not behind": {i36At(16, 9, 0), "es", "Listo, lo pasé para hoy. Te aviso a las 9:00."},
		"00:05, the hour is ahead":            {i36At(16, 0, 5), "es", "Listo, lo pasé para hoy. Te aviso a las 9:00."},
	} {
		t.Run(name, func(t *testing.T) {
			v := newI36Vault()
			res := v.say(t, i36At(15, 23, 55), i36Reading("task", "2026-10-14", true, tc.language))
			if got := v.i36Corrected(t, tc.now, res.UnitID, "2026-10-16", tc.language); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestI36_AReminderThatAlreadyRangCanNoLongerRemind: a unit whose reminder rang and
// is no longer armed did have one, so a correction to a time already past says
// Nooma can no longer remind them, not that it never could.
func TestI36_AReminderThatAlreadyRangCanNoLongerRemind(t *testing.T) {
	v := newI36Vault()
	res := v.say(t, i36Now, i36Reading("task", "2026-10-22", true, "es"))
	v.pass(t, i36At(22, 9, 5))
	want := "Listo, lo pasé para hoy a las 9:10. Ya no te puedo avisar: esa hora ya pasó."
	if got := v.i36Corrected(t, i36At(22, 9, 30), res.UnitID, "2026-10-22T09:10:00-03:00", "es"); got != want {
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

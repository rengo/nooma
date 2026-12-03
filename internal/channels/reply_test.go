package channels

import (
	"strings"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/core/classify"
	"github.com/rengo/nooma/internal/core/correction"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/core/unit"
)

// TestRenderReply_NamesTheAppointmentNotTheNudge is the defect a reader hit
// twice before anyone looked at the code.
//
//	Pablo:  tengo dentista el viernes a las 9am
//	Nooma:  Reminder set for Wed 26 Aug, 15:26.
//
// The reading was perfect and the reply reported fire_at — the instant the
// nudge goes out, which a lead time and a clamp had moved to the capture
// instant. Twice read as a misparse by the person who wrote the message.
//
// Mutation: render FireAt again and the first assertion fails.
func TestRenderReply_NamesTheAppointmentNotTheNudge(t *testing.T) {
	loc := time.FixedZone("UTC-3", -3*60*60)
	capture := time.Date(2026, 8, 26, 15, 26, 0, 0, loc)
	appointment := time.Date(2026, 8, 28, 9, 0, 0, 0, loc)

	got := RenderReply(brain.CaptureResult{
		Outcome: brain.OutcomeArmed,
		Armed: &brain.Armed{
			What: prospection.ArmTrigger, FireAt: capture, About: appointment, Immediate: true,
		},
		At: capture,
	})

	if !strings.Contains(got, "the day after tomorrow at 9:00") {
		t.Errorf("reply %q does not name the appointment — a reader cannot tell a correct "+
			"reading from a misparse", got)
	}
	if strings.Contains(got, "15:26") {
		t.Errorf("reply %q names the capture instant, which is when the NUDGE goes out and "+
			"not what the reader asked about", got)
	}
}

// TestRenderReply_ImmediateIsNotADayBefore: the gap between the appointment
// and the firing is 41 hours here, and describing that as "the day before"
// is a true duration and a false promise — the reminder arrives at once.
//
// The plan carries the clamp as its own fact for exactly this reason, and
// this test is what stops a future reader from "simplifying" it back into a
// subtraction of the two instants.
//
// Mutation: compute the phrase from About minus FireAt and this fails.
func TestRenderReply_ImmediateIsNotADayBefore(t *testing.T) {
	loc := time.FixedZone("UTC-3", -3*60*60)
	armed := brain.Armed{
		What:      prospection.ArmTrigger,
		FireAt:    time.Date(2026, 8, 26, 15, 26, 0, 0, loc),
		About:     time.Date(2026, 8, 28, 9, 0, 0, 0, loc),
		Immediate: true,
	}

	got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed})
	if !strings.Contains(got, "right away") {
		t.Errorf("reply %q does not say the reminder arrives at once; the 41-hour gap between "+
			"the appointment and the firing describes a wait that never happens", got)
	}

	// The same two instants without the clamp DO mean a wait, and must not
	// be flattened into the same sentence.
	armed.Immediate = false
	if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed}); strings.Contains(got, "right away") {
		t.Errorf("reply %q says the reminder is immediate for a firing that is not", got)
	}
}

// TestRenderReply_NamesEveryReminder: a timed event is reminded the day
// before and two hours before (ADR-0029), and the reply promises both.
//
// Mutation: render only FireAt's lead and this fails.
func TestRenderReply_NamesEveryReminder(t *testing.T) {
	about := time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)
	armed := brain.Armed{What: prospection.ArmTrigger, FireAt: about.Add(-24 * time.Hour), About: about,
		Later: []time.Time{about.Add(-2 * time.Hour)}}
	got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed})
	if !strings.Contains(got, "the day before and a few hours before") {
		t.Errorf("reply %q does not name both reminders", got)
	}
}

// TestRenderReply_ARingOnTheCaptureDayIsToday (ADR-0037): the reply reads the
// capture instant (result.At), not FireAt minus About, so a date-only event
// tomorrow told at 08:00 is "today at 09:00", not "the day before".
func TestRenderReply_ARingOnTheCaptureDayIsToday(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, zone)
	captured := time.Date(2026, 10, 19, 8, 0, 0, 0, zone)
	armed := brain.Armed{What: prospection.ArmTrigger, FireAt: time.Date(2026, 10, 19, 9, 0, 0, 0, zone), About: day, DayOnly: true}
	if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed, At: captured}); !strings.Contains(got, "I'll remind you today at 9:00.") {
		t.Errorf("date-only reply %q does not name today at 9:00", got)
	}
	// An unasked date-only event (a local midnight, ADR-0029) names its date
	// alone, not "00:00".
	armed.DayOnly = false
	if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed, At: captured}); got != "Got it, noted for tomorrow. I'll remind you today at 9:00." {
		t.Errorf("unasked date-only reply = %q", got)
	}
	timed := brain.Armed{What: prospection.ArmTrigger, FireAt: time.Date(2026, 10, 19, 19, 0, 0, 0, zone), About: time.Date(2026, 10, 20, 1, 30, 0, 0, zone)}
	if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &timed, At: captured}); !strings.Contains(got, "I'll remind you today at 19:00.") {
		t.Errorf("timed reply %q does not name today at 19:00", got)
	}
}

// A correction that found the unit already saying it is not "Corrected."
func TestRenderReply_AnUnchangedCorrectionSaysNothingChanged(t *testing.T) {
	changed := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Correction: &brain.Correction{UnitID: "u"}})
	same := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Correction: &brain.Correction{UnitID: "u", Unchanged: true}})
	if changed != "Done, I fixed it." {
		t.Errorf("changed = %q, want %q", changed, "Done, I fixed it.")
	}
	if same == changed || !strings.Contains(same, "changed nothing") {
		t.Errorf("unchanged = %q, want a reply saying nothing changed", same)
	}
}

// TestRenderReply_AMovedCorrectionNamesWhereTo: "es a las 11" answered
// "Corrected." and the user could not tell what Nooma understood. A correction
// that moves the unit says the instant it moved to, in the form the capture
// reply names it; a day alone is named without a clock. A wording-only
// correction keeps the short confirmation and claims no time.
//
// Mutation: answer say.Corrected for every applied correction and this fails.
func TestRenderReply_AMovedCorrectionNamesWhereTo(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	at := time.Date(2026, 10, 20, 11, 0, 0, 0, zone)
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, zone)
	told := time.Date(2026, 10, 15, 10, 0, 0, 0, zone)
	for _, tc := range []struct {
		name string
		lang classify.Language
		corr brain.Correction
		want string
	}{
		{"time, Spanish", classify.LanguageES, brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldEventAt, correction.FieldContent}, MovedTo: &at}, "Listo, lo pasé para el martes 20 de octubre a las 11:00."},
		{"time, English", classify.LanguageEN, brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldDueAt}, MovedTo: &at}, "Done, I moved it to Tuesday 20 October at 11:00."},
		{"a day alone", classify.LanguageES, brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldEventAt}, MovedTo: &day, MovedToDayOnly: true}, "Listo, lo pasé para el martes 20 de octubre."},
		{"wording only", classify.LanguageES, brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldContent, correction.FieldTitle}}, "Listo, lo corregí."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Language: tc.lang, At: told, Correction: &tc.corr})
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenderReply_ALeadsCorrectionNamesTheReminders: "avisame solo 1 hora
// antes" answered "Corregido." while nothing changed. A correction that set
// the event's leads names the reminders now armed, as the user said them; one
// that left none before the event says so; a moved time comes first. Leads
// that could not be set are never answered as corrected (I40).
func TestRenderReply_ALeadsCorrectionNamesTheReminders(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	at := time.Date(2026, 10, 20, 11, 0, 0, 0, zone)
	leads := []correction.Field{correction.FieldReminderLeads}
	told := time.Date(2026, 10, 15, 10, 0, 0, 0, zone)
	for _, tc := range []struct {
		name string
		corr brain.Correction
		want string
	}{
		{"one hour before", brain.Correction{UnitID: "u", Fields: leads, About: at, Reminders: []time.Time{at.Add(-time.Hour)}}, "Te aviso 1 hora antes."},
		{"moved and one hour before", brain.Correction{UnitID: "u", Fields: append([]correction.Field{correction.FieldEventAt}, leads...),
			MovedTo: &at, About: at, Reminders: []time.Time{at.Add(-time.Hour)}}, "Listo, lo pasé para el martes 20 de octubre a las 11:00. Te aviso 1 hora antes."},
		{"none left", brain.Correction{UnitID: "u", Fields: leads, About: at}, "Ya no queda ningún aviso antes de esa hora."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Language: classify.LanguageES, At: told, Correction: &tc.corr})
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
	refused := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeAsked, Language: classify.LanguageES,
		Correction: &brain.Correction{UnitID: "u", Ambiguous: true, Why: brain.AskLeadsNotSet}})
	if refused != "No cambié los avisos: solo puedo avisarte antes de algo con día y hora, hasta 30 días antes." {
		t.Errorf("refused = %q, want the leads_not_set answer", refused)
	}
}

// TestRenderReply_ACaptureNamesTheLeadsItWasGiven (I44, ADR-0045): a capture
// whose message named its leads is answered with them as the user said them,
// "1 hora antes", never the preferences' "unas horas antes".
func TestRenderReply_ACaptureNamesTheLeadsItWasGiven(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	told := time.Date(2026, 10, 20, 18, 0, 0, 0, zone)
	dentist := time.Date(2026, 10, 21, 10, 0, 0, 0, zone)
	dinner := time.Date(2026, 10, 22, 21, 0, 0, 0, zone)
	for _, tc := range []struct {
		name  string
		armed brain.Armed
		want  string
	}{
		{"one hour before", brain.Armed{What: prospection.ArmTrigger, FireAt: dentist.Add(-time.Hour), About: dentist, OwnLeads: []int{60}},
			"Listo, anotado para mañana a las 10:00. Te aviso 1 hora antes."},
		{"the day before, already behind, rings on the day", brain.Armed{What: prospection.ArmTrigger,
			FireAt: time.Date(2026, 10, 21, 9, 0, 0, 0, zone), About: dentist, OwnLeads: []int{1440}},
			"Listo, anotado para mañana a las 10:00. Te aviso ese día a las 9:00."},
		{"the day before and half an hour before", brain.Armed{What: prospection.ArmTrigger, FireAt: dinner.Add(-24 * time.Hour), About: dinner,
			Later: []time.Time{dinner.Add(-30 * time.Minute)}, OwnLeads: []int{1440, 30}},
			"Listo, anotado para pasado mañana a las 21:00. Te aviso el día anterior y 30 minutos antes."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Language: classify.LanguageES, Armed: &tc.armed, At: told})
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenderReply_ADatedTaskNamesItsDayAndTheDigest: a task arms no reminder,
// so the reply names its due day, and its hour when it has one, and says that
// morning's digest will mention it (doc 02 §7); a stored unit with no such
// day stays "Listo, anotado.".
func TestRenderReply_ADatedTaskNamesItsDayAndTheDigest(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	due := time.Date(2026, 10, 20, 0, 0, 0, 0, zone)
	told := time.Date(2026, 10, 15, 9, 0, 0, 0, zone)
	got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeStored, Language: classify.LanguageES, DueInDigest: &due, At: told})
	if want := "Listo, anotado para el martes 20 de octubre. Te lo recuerdo en el resumen de esa mañana."; got != want {
		t.Errorf("Spanish reply %q, want %q", got, want)
	}
	got = RenderReply(brain.CaptureResult{Outcome: brain.OutcomeStored, Language: classify.LanguageEN, DueInDigest: &due, At: told})
	if want := "Got it, noted for Tuesday 20 October. I'll mention it in that morning's digest."; got != want {
		t.Errorf("English reply %q, want %q", got, want)
	}
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, due.Location())
	got = RenderReply(brain.CaptureResult{Outcome: brain.OutcomeStored, Language: classify.LanguageES, DueInDigest: &at, DueInDigestTimed: true, At: told})
	if want := "Listo, anotado para el martes 20 de octubre a las 10:00. Te lo recuerdo en el resumen de esa mañana."; got != want {
		t.Errorf("a timed task answered %q, want %q", got, want)
	}
	if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeStored, Language: classify.LanguageES}); got != "Listo, anotado." {
		t.Errorf("an undated stored unit answered %q, want \"Listo, anotado.\"", got)
	}
}

// TestRenderReply_AClosedTaskIsNamed: a done that closed a task names it, in
// the message's language, and a done that closed nothing says so rather than
// confirm it (ADR-0040). Mutation: answer say.Corrected for either and this
// fails.
func TestRenderReply_AClosedTaskIsNamed(t *testing.T) {
	for _, tc := range []struct {
		lang classify.Language
		c    brain.Correction
		want string
	}{
		{"es", brain.Correction{UnitID: "u", Closed: "Renovar el pasaporte"}, "Listo, saqué «Renovar el pasaporte»."},
		{"en", brain.Correction{UnitID: "u", Closed: "Renew the passport"}, `Done, I closed "Renew the passport".`},
		{"es", brain.Correction{NothingClosed: true}, "No encontré nada pendiente para cerrar."},
		{"en", brain.Correction{NothingClosed: true}, "I found nothing open to close."},
	} {
		c := tc.c
		if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Language: tc.lang, Correction: &c}); got != tc.want {
			t.Errorf("%s %+v: reply = %q, want %q", tc.lang, tc.c, got, tc.want)
		}
	}
}

// TestRenderReply_ARecallNamesEachItemByTitleAndDay: a recall's answer lists
// each unit by its title, or its content when it has none, and when it is, in
// the capture's zone and the reply's style (ADR-0064) — never the stored
// content with the ISO date the classification wrote into it.
//
//	Pablo:  ¿cuándo era lo del oculista?
//	Nooma:  Tenías anotado turno con el oculista ayer a las 10:00.
//
// Mutation: render u.Content again and the first line fails; drop the zone
// conversion and the oculista reads 13:00; drop the midnight rule and the
// passport reads "00:00".
func TestRenderReply_ARecallNamesEachItemByTitleAndDay(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	oculist := time.Date(2026, 10, 20, 13, 0, 0, 0, time.UTC) // 10:00 in zone, as the vault returns it
	passport := time.Date(2026, 10, 23, 3, 0, 0, 0, time.UTC) // a bare day: local midnight
	result := brain.CaptureResult{
		Outcome:  brain.OutcomeRecalled,
		Language: classify.LanguageES,
		At:       time.Date(2026, 10, 21, 18, 30, 0, 0, zone),
		Recalled: []unit.Unit{
			{Title: "Turno con el oculista", Content: "Tengo turno con el oculista el 2026-10-20 a las 10:00.", EventAt: &oculist},
			{Title: "Renovar el pasaporte", Content: "Renovar el pasaporte antes del 2026-10-23.", DueAt: &passport},
			{Content: "Me gusta el café sin azúcar."},
		},
	}
	want := "Tenés 3 cosas anotadas:\n" +
		"• Turno con el oculista, ayer a las 10:00\n" +
		"• Renovar el pasaporte, para pasado mañana\n" +
		"• Me gusta el café sin azúcar."
	if got := RenderReply(result); got != want {
		t.Errorf("recall answered\n%q\nwant\n%q", got, want)
	}
}

// TestRenderReply_ANameRepeatedOnlyInTheTitleKeepsItsCapital: the unit's
// first word is a name that appears again past the first word of the title
// alone, and the content has no such word.
//
// Mutation: read only the content for names and "Ana" is lowered.
func TestRenderReply_ANameRepeatedOnlyInTheTitleKeepsItsCapital(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	got := RenderReply(brain.CaptureResult{
		Outcome:  brain.OutcomeRecalled,
		Language: classify.LanguageES,
		At:       time.Date(2026, 10, 21, 18, 30, 0, 0, zone),
		Recalled: []unit.Unit{{Title: "Ana almuerza con Ana", Content: "Almuerzo familiar."}},
	})
	if want := "Tenés anotado: Ana almuerza con Ana."; got != want {
		t.Errorf("reply = %q, want %q", got, want)
	}
}

// TestRenderReply_ATimerNamesTheMomentItRings: "avisame en 20 minutos" at
// 10:08 is told the one moment it rings, and nothing before it.
func TestRenderReply_ATimerNamesTheMomentItRings(t *testing.T) {
	art := time.FixedZone("ART", -3*60*60)
	armed := brain.Armed{What: prospection.ArmTimer, FireAt: time.Date(2026, 10, 26, 10, 28, 0, 0, art)}
	armed.About = armed.FireAt
	got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeArmed, Armed: &armed, Language: classify.LanguageES,
		At: time.Date(2026, 10, 26, 10, 8, 0, 0, art)})
	if got != "Listo, te aviso a las 10:28." {
		t.Errorf("timer reply = %q, want %q", got, "Listo, te aviso a las 10:28.")
	}
}

// TestRenderReply_AnUnarmedEventAtMidnightIsADayAlone: an event read as a bare
// date and given no reminder is named by its day, never as "a las 0:00"
// (ADR-0047); one with a time of day keeps its clock.
func TestRenderReply_AnUnarmedEventAtMidnightIsADayAlone(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	told := time.Date(2026, 10, 15, 9, 0, 0, 0, zone)
	day := time.Date(2026, 10, 20, 0, 0, 0, 0, zone)
	timed := time.Date(2026, 10, 20, 0, 30, 0, 0, zone)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"a day alone", day, "Listo, anotado para el martes 20 de octubre."},
		{"a time of day", timed, "Listo, anotado para el martes 20 de octubre a las 0:30."},
	} {
		got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeStored, Language: classify.LanguageES, NotArmedFor: &tc.at, At: told})
		if got != tc.want {
			t.Errorf("%s: reply %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRenderReply_ACorrectionThatLeavesNoRingSaysSo (client ruling 2026-12-03):
// an asked reminder a correction leaves with no ring is said as Nooma can no longer
// remind them, with the reason in the person's language: the time already passed,
// every lead behind with nothing sent at once, or, for a day alone, that the day's
// reminder hour has gone by. A unit that never had a reminder is told "I can't
// remind you", not "anymore". An asked event says it too, whatever the case order of
// the reply: it never promises a ring beside it.
//
// Mutation: drop the no-ring case from the reply and each row fails; send
// every reason to one sentence and the rows of the others fail; promise the
// event's ring before the no-ring case and the Event rows fail.
func TestRenderReply_ACorrectionThatLeavesNoRingSaysSo(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	at := time.Date(2026, 10, 16, 10, 51, 0, 0, zone)
	told := time.Date(2026, 10, 16, 10, 50, 0, 0, zone)
	today := time.Date(2026, 10, 16, 0, 0, 0, 0, zone)
	nine := time.Date(2026, 10, 16, 9, 0, 0, 0, zone)
	for _, tc := range []struct {
		name  string
		lang  classify.Language
		ring  brain.Ring
		moved *time.Time
		want  string
	}{
		{"past, Spanish", classify.LanguageES, brain.Ring{None: prospection.RefusalAlreadyPast}, &at,
			"Listo, lo pasé para hoy a las 10:51. Ya no te puedo avisar: esa hora ya pasó."},
		{"past, English", classify.LanguageEN, brain.Ring{None: prospection.RefusalAlreadyPast}, &at,
			"Done, I moved it to today at 10:51. I can't remind you anymore: that time has already passed."},
		{"never had one, Spanish", classify.LanguageES, brain.Ring{None: prospection.RefusalAlreadyPast, Never: true}, &at,
			"Listo, lo pasé para hoy a las 10:51. No te puedo avisar: esa hora ya pasó."},
		{"never had one, English", classify.LanguageEN, brain.Ring{None: prospection.RefusalAlreadyPast, Never: true}, &at,
			"Done, I moved it to today at 10:51. I can't remind you: that time has already passed."},
		{"leads behind, Spanish", classify.LanguageES, brain.Ring{None: prospection.RefusalLeadsBehind}, &at,
			"Listo, lo pasé para hoy a las 10:51. Ya no te puedo avisar: queda muy poco tiempo para esa hora."},
		{"leads behind, English", classify.LanguageEN, brain.Ring{None: prospection.RefusalLeadsBehind}, &at,
			"Done, I moved it to today at 10:51. I can't remind you anymore: too little time is left before it."},
		{"an event, past, Spanish", classify.LanguageES, brain.Ring{None: prospection.RefusalAlreadyPast, Event: true}, &at,
			"Listo, lo pasé para hoy a las 10:51. Ya no te puedo avisar: esa hora ya pasó."},
		{"an event, leads behind, English", classify.LanguageEN, brain.Ring{None: prospection.RefusalLeadsBehind, Event: true}, &at,
			"Done, I moved it to today at 10:51. I can't remind you anymore: too little time is left before it."},
		{"a day alone whose hour went by today, Spanish", classify.LanguageES,
			brain.Ring{None: prospection.RefusalLeadsBehind, DayOnly: true, At: nine}, &today,
			"Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		{"a day alone whose hour went by today, English", classify.LanguageEN,
			brain.Ring{None: prospection.RefusalLeadsBehind, DayOnly: true, At: nine}, &today,
			"Done, I moved it to today. I can't remind you anymore: today's reminder was at 9:00."},
		{"a day alone too close to midnight for an at-once ring says the hour too", classify.LanguageES,
			brain.Ring{None: prospection.RefusalTooLate, DayOnly: true, At: nine}, &today,
			"Listo, lo pasé para hoy. Ya no te puedo avisar: el aviso de hoy era a las 9:00."},
		{"an event day alone, never had one, Spanish", classify.LanguageES,
			brain.Ring{None: prospection.RefusalLeadsBehind, DayOnly: true, At: nine, Event: true, Never: true}, &today,
			"Listo, lo pasé para hoy. No te puedo avisar: el aviso de hoy era a las 9:00."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corr := brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldDueAt}, MovedTo: tc.moved,
				MovedToDayOnly: tc.moved == &today, Rings: &tc.ring}
			if got := RenderReply(brain.CaptureResult{Outcome: brain.OutcomeCorrected, Language: tc.lang, At: told, Correction: &corr}); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenderReply_ANoRingSentenceNeverSitsBesideAnotherAboutReminders: a remind-me
// that answered with its own refusal, or with a reminder it armed, says that and
// not the no-ring sentence too: one sentence about reminders, never two. The
// reasons differ on purpose, so the sentence said is the one the remind-me owns.
func TestRenderReply_ANoRingSentenceNeverSitsBesideAnotherAboutReminders(t *testing.T) {
	zone := time.FixedZone("UTC-3", -3*60*60)
	at := time.Date(2026, 10, 16, 10, 51, 0, 0, zone)
	told := time.Date(2026, 10, 16, 10, 50, 0, 0, zone)
	corr := brain.Correction{UnitID: "u", Fields: []correction.Field{correction.FieldEventAt}, MovedTo: &at,
		Rings: &brain.Ring{None: prospection.RefusalAlreadyPast, Event: true}}
	for name, tc := range map[string]struct {
		result brain.CaptureResult
		want   string
	}{
		"a refused remind-me": {brain.CaptureResult{ArmRefused: &brain.ArmRefused{Why: prospection.RefusalAlreadyPast}},
			"Listo, lo pasé para hoy a las 10:51. Lo anoté, pero no te puse aviso: esa hora ya pasó."},
		"an armed remind-me": {brain.CaptureResult{Armed: &brain.Armed{What: prospection.ArmTrigger, FireAt: at.Add(time.Hour), About: at.Add(2 * time.Hour)}},
			"Listo, lo pasé para hoy a las 10:51. Te aviso unas horas antes."},
	} {
		t.Run(name, func(t *testing.T) {
			tc.result.Outcome, tc.result.Language, tc.result.At, tc.result.Correction = brain.OutcomeCorrected, classify.LanguageES, told, &corr
			got := RenderReply(tc.result)
			if got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, "Ya no te puedo avisar") {
				t.Errorf("reply = %q says the no-ring sentence beside the remind-me's own", got)
			}
			if n := strings.Count(got, "aviso"); n != 1 {
				t.Errorf("reply = %q names reminders %d times, want once", got, n)
			}
		})
	}
}

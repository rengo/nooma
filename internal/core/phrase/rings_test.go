package phrase

import (
	"testing"
	"time"

	"github.com/rengo/nooma/internal/core/classify"
)

// TestSet_RingsAt_SaysWhenAReminderRingsInEachLanguage: the hour alone on now's
// day, the day and hour on another, the day alone for a day, and "right away"
// for one armed at once, as one sentence of the language.
func TestSet_RingsAt_SaysWhenAReminderRingsInEachLanguage(t *testing.T) {
	zone := time.FixedZone("ART", -3*60*60)
	now := time.Date(2026, 10, 16, 10, 42, 0, 0, zone)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 10, day, hour, minute, 0, 0, zone) }
	for name, tc := range map[string]struct {
		fire               time.Time
		dayOnly, immediate bool
		en, es             string
	}{
		"the hour alone on today":          {at(16, 12, 15), false, false, "I'll remind you at 12:15.", "Te aviso a las 12:15."},
		"one o'clock keeps its article":    {at(17, 1, 0), false, false, "I'll remind you tomorrow at 1:00.", "Te aviso mañana a la 1:00."},
		"the day and hour tomorrow":        {at(17, 10, 45), false, false, "I'll remind you tomorrow at 10:45.", "Te aviso mañana a las 10:45."},
		"the day and hour further ahead":   {at(23, 10, 45), false, false, "I'll remind you on Friday 23 October at 10:45.", "Te aviso el viernes 23 de octubre a las 10:45."},
		"a day alone":                      {at(23, 9, 0), true, false, "I'll remind you on Friday 23 October.", "Te aviso el viernes 23 de octubre."},
		"a day alone today":                {at(16, 11, 0), true, false, "I'll remind you today.", "Te aviso hoy."},
		"at once, whatever instant it has": {now, false, true, "I'll remind you right away.", "Te aviso ahora mismo."},
	} {
		t.Run(name, func(t *testing.T) {
			for lang, want := range map[classify.Language]string{classify.LanguageEN: tc.en, classify.LanguageES: tc.es} {
				if got := For(lang).RingsAt(tc.fire, now, tc.dayOnly, tc.immediate); got != want {
					t.Errorf("%s: %q, want %q", lang, got, want)
				}
			}
		})
	}
}

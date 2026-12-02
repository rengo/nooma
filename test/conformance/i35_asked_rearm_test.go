// Package conformance — see test/conformance/doc.go for the package contract.
package conformance

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/core/unit"
	"github.com/rengo/nooma/internal/ports"
)

// i35Asked seeds a unit the user asked to be reminded of, due at due, with one
// armed asked row of payload p firing at fireAt.
func (v i35Vault) asked(t *testing.T, typ unit.Type, due, fireAt, now time.Time, p ports.TriggerPayload) {
	t.Helper()
	u := unit.Unit{ID: "asked", Type: typ, Status: unit.StatusPool, Content: "asked", RemindMe: true, Source: "chat",
		CreatedAt: now.AddDate(0, 0, -7), UpdatedAt: now}
	if typ == unit.TypeEvent {
		u.EventAt = &due
	} else {
		u.DueAt = &due
	}
	if err := v.units.Create(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	p.ActionText, p.About, p.Asked = "asked", due, true
	if err := v.triggers.Create(context.Background(), ports.Trigger{ID: "ring", UnitID: &u.ID, Kind: ports.TriggerKindTimeBased,
		Payload: p, FireAt: &fireAt}); err != nil {
		t.Fatal(err)
	}
}

// save changes one preference with the others as they are in force.
func (v i35Vault) save(t *testing.T, change func(*brain.Preferences)) {
	t.Helper()
	p, err := v.svc.Preferences(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	change(&p)
	if _, err := v.svc.Save(context.Background(), p); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

// TestI35_DateOnlyAtSaveMovesAskedDayOnly (D9): an asked day alone rings at the
// date-only hour read from its row's day_only, so a save of that hour moves it.
func TestI35_DateOnlyAtSaveMovesAskedDayOnly(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, i36Zone)
	v := newI35(t, now)
	v.asked(t, unit.TypeTask, i36At(23, 0, 0), i36At(23, 9, 0), now, ports.TriggerPayload{DayOnly: true})

	v.save(t, func(p *brain.Preferences) { p.DateOnlyAt = "08:30" })

	if got := v.armedAt(t, "asked"); len(got) != 1 || !got[0].Equal(i36At(23, 8, 30)) {
		t.Fatalf("armed = %v, want the one row at 08:30", got)
	}
	if n := v.count(t, ports.ActionConfigReminderMoved); n != 1 {
		t.Errorf("config.reminder.moved rows = %d, want 1", n)
	}
	if rows, _ := v.triggers.ArmedForUnit(context.Background(), "asked"); !rows[0].Payload.DayOnly || !rows[0].Payload.Asked {
		t.Errorf("payload = %+v, want it still an asked day alone", rows[0].Payload)
	}
}

// TestI35_ASaveKeepsTheStoredRemindMeLead: the lead is not a field of the form,
// so a save of another preference re-arms an asked reminder at the lead stored,
// not at none.
func TestI35_ASaveKeepsTheStoredRemindMeLead(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, i36Zone)
	v := newI35(t, now)
	lead := 30
	v.cfg.SeedConfig(t, ports.VaultConfig{RemindMeLeadMinutes: &lead})
	v.asked(t, unit.TypeTask, i36At(23, 10, 0), i36At(23, 9, 30), now, ports.TriggerPayload{LeadMinutes: 30, UserLeadsMinutes: []int{30}, NightExempt: true})

	v.save(t, func(p *brain.Preferences) { p.QuietEnd = "07:30" })

	if got := v.armedAt(t, "asked"); len(got) != 1 || !got[0].Equal(i36At(23, 9, 30)) {
		t.Fatalf("armed = %v, want the asked reminder still 30 minutes before", got)
	}
	if n := v.count(t, ports.ActionConfigReminderMoved); n != 0 {
		t.Errorf("config.reminder.moved rows = %d, want none", n)
	}
}

// TestI35_AnAskedEventKeepsItsAskedRingThroughASave: the leads of an event the
// user asked about change, and its asked reminder stays beside them instead of
// being taken for a surplus lead.
func TestI35_AnAskedEventKeepsItsAskedRingThroughASave(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, i36Zone)
	v := newI35(t, now)
	v.asked(t, unit.TypeEvent, i36At(23, 10, 0), i36At(23, 9, 45), now, ports.TriggerPayload{LeadMinutes: 15, UserLeadsMinutes: []int{15}, NightExempt: true})

	v.save(t, func(p *brain.Preferences) { p.LeadMinutes = []int{60} })

	got, err := v.triggers.ArmedForUnit(context.Background(), "asked")
	if err != nil {
		t.Fatal(err)
	}
	var fires []time.Time
	for _, g := range got {
		fires = append(fires, g.FireAt)
	}
	if want := []time.Time{i36At(23, 9, 0), i36At(23, 9, 45)}; !slices.EqualFunc(fires, want, time.Time.Equal) || !got[1].Payload.Asked {
		t.Fatalf("armed = %v, want the 60-minute lead and the asked 09:45 ring", fires)
	}
}

// TestI35_ASaveThatDoesNotTouchAnAskedReminderMovesNothing: a re-arm that has
// nothing to change for an asked unit writes no row for it.
func TestI35_ASaveThatDoesNotTouchAnAskedReminderMovesNothing(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, i36Zone)
	v := newI35(t, now)
	v.asked(t, unit.TypeTask, i36At(23, 10, 0), i36At(23, 9, 45), now, ports.TriggerPayload{LeadMinutes: 15, UserLeadsMinutes: []int{15}, NightExempt: true})

	v.save(t, func(p *brain.Preferences) { p.EveningAt = "21:00" })

	if n := v.count(t, ports.ActionConfigReminderMoved) + v.count(t, ports.ActionConfigReminderArmed) + v.count(t, ports.ActionConfigReminderCancelled); n != 0 {
		t.Errorf("config.reminder rows = %d, want none", n)
	}
	if got := v.armedAt(t, "asked"); len(got) != 1 || !got[0].Equal(i36At(23, 9, 45)) {
		t.Errorf("armed = %v, want it untouched", got)
	}
}

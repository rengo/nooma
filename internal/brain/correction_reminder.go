package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/rengo/nooma/internal/core/classify"
	"github.com/rengo/nooma/internal/core/correction"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/core/unit"
	"github.com/rengo/nooma/internal/ports"
)

// followReminder makes an event unit's armed triggers follow a corrected
// event_at, and an asked unit's follow its corrected instant whatever its type
// (followAsked, D9) (doc 02 §5 step 4, I29): prospection.Follow decides, by the
// functions a fresh capture arms with, and each move, creation or expiry
// writes its change-shaped decision row before its trigger write —
// ADR-0016's order, applied to the reminder. A due_at edit, or a unit of
// any other type, moves no trigger: nothing a unit-keeping capture arms
// is about either, unless the user asked to be reminded of it. What every armed reminder SAYS, though, follows the
// unit's text and title whatever its type, whether or not a date moved:
// a reminder moved with the date takes the unit's text as it is now
// (moveReminder, sayBody), and a wording or title edit with no moved date
// rewrites the rest (retextReminders). Both compare with the text now, not
// the text before, so a retried correction repairs a row a failed step
// left stale.
//
// c is the correction's reading, which says whether its instant is a bare date.
// It returns when the asked reminder of a unit whose instant moved now rings, for
// the reply to say (followAsked), and nil for every other path.
func (r correctionRunner) followReminder(ctx context.Context, target unit.Unit, plan []correction.Edit, interruptLevel *float64, c classify.Classification, now time.Time) (*Ring, error) {
	var eventAt time.Time
	moved, dateMoved := false, false
	// What the armed reminders say follows what the unit will say: its title
	// after the edits, else its content.
	changed := target
	editsWhatTheUnitSays := false
	if target.EventAt != nil {
		eventAt = *target.EventAt
	}
	for _, e := range plan {
		if v, ok := e.EventAt(); ok {
			eventAt, moved, dateMoved = v, true, true
		}
		if _, ok := e.DueAt(); ok {
			dateMoved = true
		}
		// New leads re-plan the event at its instant as moving it does (I40).
		if v, ok := e.ReminderLeads(); ok {
			changed.ReminderLeads, moved = v, target.EventAt != nil || moved
		}
		if v, ok := e.Content(); ok {
			changed.Content = v
			editsWhatTheUnitSays = true
		}
		if v, ok := e.Title(); ok {
			changed.Title = v
			editsWhatTheUnitSays = true
		}
	}
	body := shownText(changed)
	// An asked unit's reminder follows its instant, whichever field holds it.
	if after := edited(target, plan); target.RemindMe && dateMoved {
		if at, asked := askedAt(after); asked {
			return r.followAsked(ctx, target, at, body, changed.ReminderLeads, interruptLevel, askedDayOnly(after, c), now)
		}
	}
	if target.Type != unit.TypeEvent || !moved {
		// Nothing is re-planned (a task or a due_at has no lead to follow), but what
		// an armed reminder says when its unit cannot be read later must still be
		// what the unit says now, whatever its type: a recurring reminder's unit is
		// an event, and an asked task's reminder is armed on a task. A correction
		// the unit already holds (a retry) reaches here too, which is how a row a
		// failed step left stale is repaired.
		if editsWhatTheUnitSays {
			return nil, r.retextReminders(ctx, target, body, now, retextAfterCorrection())
		}
		return nil, nil
	}

	armed, err := r.triggers.ArmedForUnit(ctx, target.ID)
	if err != nil {
		return nil, fmt.Errorf("correction: read reminders of unit %q: %w", target.ID, err)
	}
	live, byID := liveSet(armed)
	prefs := reminderPrefs(ctx, r.config).WithEventLeads(changed.ReminderLeads)
	f := prospection.Follow(eventAt, live, prefs, interruptLevel, now)
	// An event the user asked to be reminded of keeps its asked ring, asked
	// and exempt from the night, beside its leads (ADR-0031, ADR-0045).
	if target.RemindMe {
		f = prospection.FollowAsked(eventAt, true, !prospection.TimedEvent(eventAt, now.Location()), live, nil, prefs, interruptLevel, now, now)
	}
	w := reminderSet{triggers: r.triggers, log: r.log, ids: r.ids, cause: correctionCause()}
	// A moved reminder says what the unit says now, whatever it said before: a
	// retry after a failed step finds the unit already holding the new text.
	return nil, w.apply(ctx, target, f, byID, eventAt, body, true, now)
}

// followAsked is the asked unit's reminders after its instant moved to at: what
// a capture of the same request would arm there, the live ones carried onto it
// (prospection.FollowAsked). A unit with no reminder row of any kind has had
// nothing armed, rung or put off, so it is armed as a capture would, at once
// when its lead is behind (I29, prospection.FirstAsked); one that had a
// reminder never gets one at once from a correction. It returns when the asked
// reminder now rings (askedRing), nil when nothing is left to ring.
func (r correctionRunner) followAsked(ctx context.Context, target unit.Unit, at time.Time, body string, leads []int, interruptLevel *float64, dayOnly bool, now time.Time) (*Ring, error) {
	armed, err := r.triggers.ArmedForUnit(ctx, target.ID)
	if err != nil {
		return nil, fmt.Errorf("correction: read reminders of unit %q: %w", target.ID, err)
	}
	live, byID := liveSet(armed)
	// The reminders the unit ever had, at any status: the one that already rang
	// still says whether its instant is a day alone.
	oneShots, err := r.triggers.OneShotForUnit(ctx, target.ID)
	if err != nil {
		return nil, fmt.Errorf("correction: read the reminders of unit %q at every status: %w", target.ID, err)
	}
	// A midnight the unit's latest reminder calls a day alone is still one: the
	// model may write a bare day as a timestamp (D9). A named midnight of a unit
	// whose reminders are timed is not, and neither is one of a unit that never
	// had a reminder: with none to say so, a midnight is a time.
	if !dayOnly && atMidnight(&at, now) {
		dayOnly = latestWasDayOnly(armed, oneShots)
	}
	prefs := reminderPrefs(ctx, r.config).WithEventLeads(leads)
	event := target.Type == unit.TypeEvent
	f := prospection.FollowAsked(at, event, dayOnly, live, nil, prefs, interruptLevel, now, now)
	if len(armed) == 0 && len(oneShots) == 0 {
		f = prospection.FirstAsked(at, event, dayOnly, prefs, interruptLevel, now, now)
	}
	w := reminderSet{triggers: r.triggers, log: r.log, ids: r.ids, cause: correctionCause()}
	if err := w.apply(ctx, target, f, byID, at, body, true, now); err != nil {
		return nil, err
	}
	ring := askedRing(f, leads, event, now)
	if ring != nil && ring.None != prospection.RefusalNone {
		ring.Never = len(armed) == 0 && len(oneShots) == 0
		// A day alone corrected to today has no clock time to be short of, whichever
		// reason the plan carries (the at-once margin gives a different one in the last
		// minutes of the day): the reason is its reminder hour, which has gone by. An
		// earlier day is past, and a later day's hour is still ahead.
		if dayOnly && ring.None != prospection.RefusalAlreadyPast {
			ring.DayOnly, ring.At = true, dayReminderAt(at, prefs.DateOnlyAt, now.Location())
		}
	}
	return ring, nil
}

// askedRing is every reminder f arms for an asked unit, in the user's zone (now's),
// earliest first (the plans are in firing order): the asked ring and, for an
// event, the leads beside it, so the reply names the set the unit really has and
// not one ring of it. When f arms no asked reminder (its time is past, or every lead
// is behind) the Ring says none is left, and why (None), so the reply tells the
// person instead of the old reminder going in silence. nil when f has no plan of
// an asked reminder at all, which is a recurring one. The
// plans, not the rows, are what is said: a move that changed nothing wrote nothing
// and still rings there. A recurring reminder's plan is not an asked one, so a
// moved asked recurring reminder says no ring: it rings at the instant named.
// About is in the user's zone because the reply counts days in it; the phrase set
// reads each ring in its own.
func askedRing(f prospection.Following, ownLeads []int, event bool, now time.Time) *Ring {
	var arms []prospection.Plan
	asked, dayOnly := false, false
	for _, p := range f.Plans {
		if p.What != prospection.ArmNothing {
			arms = append(arms, p)
			asked, dayOnly = asked || p.Asked, dayOnly || p.DayOnly
		}
	}
	if !asked {
		return noRing(f, ownLeads, event)
	}
	ring := &Ring{At: arms[0].FireAt, About: arms[0].About.In(now.Location()),
		DayOnly: dayOnly, Immediate: arms[0].Immediate, OwnLeads: ownLeads, Event: event}
	for _, p := range arms[1:] {
		ring.Later = append(ring.Later, p.FireAt)
	}
	return ring
}

// noRing is the Ring of an asked unit whose follow arms no asked reminder: the
// reason its one ArmNothing plan carries. A plan with none is an asked ring
// every lead of which is behind, once a correction's at-once reminder is dropped
// (prospection.FollowAsked). nil for a follow that is not that, which a recurring
// reminder's is.
func noRing(f prospection.Following, ownLeads []int, event bool) *Ring {
	if len(f.Plans) != 1 || f.Plans[0].What != prospection.ArmNothing {
		return nil
	}
	why := f.Plans[0].Why
	if why == prospection.RefusalNone {
		why = prospection.RefusalLeadsBehind
	}
	return &Ring{OwnLeads: ownLeads, Event: event, None: why}
}

// dayReminderAt is when a day alone's reminder rings: at's local day at the
// date-only hour, in zone.
func dayReminderAt(at time.Time, hour prospection.TimeOfDay, zone *time.Location) time.Time {
	y, m, d := at.In(zone).Date()
	return time.Date(y, m, d, hour.Hour, hour.Minute, 0, 0, zone)
}

// latestWasDayOnly is whether the unit's latest reminder was set for a day alone.
// The reminders armed now are the latest set, whatever fires after them: an
// expired one that would have fired later is older, and says nothing. With
// none armed (the usual one already rang), the one of rows, at any status, that
// fires last says it; with no row at all, the unit never had a reminder and
// there is none to say it, so it is not a day.
func latestWasDayOnly(armed, rows []ports.DueTrigger) bool {
	if len(armed) > 0 {
		rows = armed
	}
	if len(rows) == 0 {
		return false
	}
	return slices.MaxFunc(rows, func(a, b ports.DueTrigger) int { return a.FireAt.Compare(b.FireAt) }).Payload.DayOnly
}

// askedDayOnly is whether c reads the instant u is reminded about, the field
// askedAt picks, as a bare date: a day alone read of the other field says nothing
// of it.
func askedDayOnly(u unit.Unit, c classify.Classification) bool {
	eventFlag, dueFlag := c.EventAtDayOnly && c.EventAt != nil, c.DueAtDayOnly && c.DueAt != nil
	own, ownFlag, otherFlag := u.DueAt, dueFlag, eventFlag
	if u.Type == unit.TypeEvent {
		own, ownFlag, otherFlag = u.EventAt, eventFlag, dueFlag
	}
	if own != nil {
		return ownFlag
	}
	return otherFlag
}

// retextCause is why a reminder's text is rewritten: the action its row carries and
// the rationale (one %q, the unit's id).
type retextCause struct {
	action    ports.DecisionAction
	rationale string
}

// retextAfterCorrection is the user's wording or title edit: a moved reminder.
func retextAfterCorrection() retextCause {
	return retextCause{ports.ActionCorrectionReminderMoved,
		"changed what the reminder of unit %q says to the unit's corrected text"}
}

// retextAfterNaming is Nooma's own: it just gave the unit a title (the row named
// says on which path), and no correction is behind it, so the row is not a
// correction's.
func retextAfterNaming(named ports.DecisionAction) retextCause {
	action := ports.ActionTitleReminderRetexted
	switch named {
	case ports.ActionCaptureTitleNamed:
		action = ports.ActionCaptureTitleReminderRetexted
	case ports.ActionCorrectionTitleNamed:
		action = ports.ActionCorrectionTitleReminderRetexted
	}
	return retextCause{action, "changed what the reminder of unit %q says to the title Nooma just gave the unit"}
}

// retextReminders rewrites the text of the unit's armed reminders to now, what
// the unit says after the correction, with no change to when they fire. A row is
// compared with that current text rather than with what the unit said before, so
// a correction the unit already holds (a retry after a failed step) repairs a row
// the first attempt left saying the old name. Each rewrite is recorded first, as a
// moved reminder whose only field is action_text (ADR-0016's order).
func (r correctionRunner) retextReminders(ctx context.Context, target unit.Unit, now string, at time.Time, cause retextCause) error {
	armed, err := r.triggers.ArmedForUnit(ctx, target.ID)
	if err != nil {
		return fmt.Errorf("correction: read reminders of unit %q: %w", target.ID, err)
	}
	w := reminderSet{triggers: r.triggers, log: r.log, ids: r.ids, cause: correctionCause()}
	for _, t := range armed {
		if t.Payload.ActionText == now {
			continue
		}
		was := t.Payload.ActionText
		payload := t.Payload
		payload.ActionText = now
		if err := w.recordReminder(ctx, cause.action, fmt.Sprintf(cause.rationale, target.ID),
			reminderChange{UnitID: target.ID, TriggerID: t.ID, Fields: []string{"action_text"},
				Previous: map[string]any{"action_text": was}, Next: map[string]any{"action_text": now}}, at); err != nil {
			return err
		}
		if err := r.triggers.Reschedule(ctx, t.ID, ports.TriggerMove{FireAt: t.FireAt, Payload: payload, RecurrenceAnchor: t.RecurrenceAnchor}); err != nil {
			return fmt.Errorf("correction: change the text of reminder %q: %w", t.ID, err)
		}
	}
	return nil
}

// liveSet is a unit's armed triggers as Follow reads them, and by id.
func liveSet(armed []ports.DueTrigger) ([]prospection.Live, map[string]ports.DueTrigger) {
	live := make([]prospection.Live, len(armed))
	byID := make(map[string]ports.DueTrigger, len(armed))
	for i, t := range armed {
		live[i] = prospection.Live{ID: t.ID, FireAt: t.FireAt, Rule: t.RecurrenceRule}
		byID[t.ID] = t
	}
	return live, byID
}

// reminderCause is why a unit's armed set is followed: the three rows it
// writes and the words its rationales use.
type reminderCause struct {
	op                      string
	moved, armed, cancelled ports.DecisionAction
	movedWith, armedFor     string
	carried, quiet, passed  string
	covered                 string
}

// correctionCause is a corrected event date's (I29).
func correctionCause() reminderCause {
	return reminderCause{
		op:    "correction",
		moved: ports.ActionCorrectionReminderMoved, armed: ports.ActionCorrectionReminderArmed, cancelled: ports.ActionCorrectionReminderCancelled,
		movedWith: "with its corrected date", armedFor: "for unit %q's corrected date",
		carried: "another reminder of the unit carries the corrected date",
		quiet:   "every moment left before the corrected date is in quiet hours, when nothing is sent",
		passed:  "the corrected date has already passed",
		covered: "a reminder of the event already sent covers its leads",
	}
}

// reminderSet writes what Follow decided for one unit, each move, creation
// or expiry recorded before its trigger write (ADR-0016's order).
type reminderSet struct {
	triggers ports.TriggerRepo
	log      ports.DecisionLog
	ids      ports.IDGen
	cause    reminderCause
	// tally, when set, counts each change; dry then writes none of them.
	tally *reminderTally
	dry   bool
}

func (r reminderSet) apply(ctx context.Context, target unit.Unit, f prospection.Following, byID map[string]ports.DueTrigger, eventAt time.Time, body string, sayBody bool, now time.Time) error {
	for i, plan := range f.Plans {
		var err error
		switch {
		case f.Carry[i] != "":
			err = r.moveReminder(ctx, target, byID[f.Carry[i]], plan, eventAt, body, sayBody, now)
		case plan.What != prospection.ArmNothing:
			err = r.armReminder(ctx, target.ID, body, plan, now)
		}
		if err != nil {
			return err
		}
	}
	for _, id := range f.Expire {
		if err := r.cancelReminder(ctx, target.ID, byID[id], f.Plans[0], now); err != nil {
			return err
		}
	}
	return nil
}

// moveReminder reschedules t to plan, with the payload a fresh arming of
// plan writes. Its text is body, what the unit says now, when sayBody (a
// correction: the plan's text already carries the moved date, and a retry finds
// the unit holding the new text while the row still says the old); otherwise
// it follows the date through followTriggerText (the preference re-arm and the
// due scan's re-plan, which edit no text). A move that changes nothing the reminder says or is read by writes nothing:
// not its instant, its text, its lead, what it is about, the leads it
// serves or its anchor. lead_days is not
// compared: only a legacy reminder carries one, nothing but the text
// follower reads it, and a new arming of the same date never does.
func (r reminderSet) moveReminder(ctx context.Context, target unit.Unit, t ports.DueTrigger, plan prospection.Plan, eventAt time.Time, body string, sayBody bool, now time.Time) error {
	text := followTriggerText(t, target.EventAt, eventAt, now.Location())
	if sayBody {
		text = body // the unit says this now; so does every reminder moved with it
	}
	move := ports.TriggerMove{FireAt: plan.FireAt, Payload: armedPayload(text, plan)}
	// A catch-up is owed for one event instant: moved onto another it is an
	// ordinary reminder, and the new instant is owed its own.
	move.Payload.CatchUp = t.Payload.CatchUp && t.Payload.About.Equal(plan.About)

	fields := []string{}
	previous, next := map[string]any{}, map[string]any{}
	// Compared at the store's own precision: fire_at is kept to the second,
	// and a pull to now carries the clock's sub-second part.
	if !t.FireAt.Truncate(time.Second).Equal(plan.FireAt.Truncate(time.Second)) {
		fields = append(fields, "fire_at")
		previous["fire_at"], next["fire_at"] = rfc3339(t.FireAt), rfc3339(plan.FireAt)
	}
	if text != t.Payload.ActionText {
		fields = append(fields, "action_text")
		previous["action_text"], next["action_text"] = t.Payload.ActionText, text
	}
	// The leads are what name the event: the due scan reads fire_at plus
	// lead_minutes as its instant (ADR-0029 D4), so a lead that changed under
	// an unchanged fire_at is a move, not a no-op.
	if want := move.Payload; want.LeadMinutes != t.Payload.LeadMinutes {
		fields = append(fields, "lead_minutes")
		previous["lead_minutes"], next["lead_minutes"] = t.Payload.LeadMinutes, want.LeadMinutes
	}
	// What it is about and which leads it serves are what a later re-arm
	// reads back as sent (doc 02 §7): a lead merged into it, or a row from
	// before they were recorded, is a move even at an unchanged fire_at.
	if want := move.Payload; !want.About.Equal(t.Payload.About) {
		fields = append(fields, "event_at")
		previous["event_at"], next["event_at"] = instantText(t.Payload.About), instantText(want.About)
	}
	if want := move.Payload; !slices.Equal(want.UserLeadsMinutes, t.Payload.UserLeadsMinutes) {
		fields = append(fields, "user_leads_minutes")
		previous["user_leads_minutes"], next["user_leads_minutes"] = t.Payload.UserLeadsMinutes, want.UserLeadsMinutes
	}
	if plan.What == prospection.ArmRecurring {
		a := plan.Anchor
		move.RecurrenceAnchor = &a
		if was := anchorText(t.RecurrenceAnchor); was != anchorText(&a) {
			fields = append(fields, "recurrence_anchor")
			previous["recurrence_anchor"], next["recurrence_anchor"] = was, anchorText(&a)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	if r.tally != nil {
		r.tally.moved++
	}
	if r.dry {
		return nil
	}

	if err := r.recordReminder(ctx, r.cause.moved,
		fmt.Sprintf("moved the reminder of unit %q %s: %s", target.ID, r.cause.movedWith, armRationale(plan)),
		reminderChange{UnitID: target.ID, TriggerID: t.ID, Fields: fields, Previous: previous, Next: next,
			About: rfc3339(plan.About), Immediate: plan.Immediate}, now); err != nil {
		return err
	}
	if err := r.triggers.Reschedule(ctx, t.ID, move); err != nil {
		return fmt.Errorf("%s: move reminder %q: %w", r.cause.op, t.ID, err)
	}
	return nil
}

// followTriggerText rewrites t's text from the instant it was about to
// eventAt. That instant is the unit's previous event_at; when the unit
// already holds eventAt it is the trigger's own, fire_at plus its lead (days
// for a recurring trigger, minutes for an event reminder), exact unless the
// firing had been pulled forward to its capture. A correction does not use
// it any more (it passes sayBody and the unit's current text, so its retry is
// repaired by the text, not by this guess); the preference re-arm and the due
// scan's re-plan still do.
func followTriggerText(t ports.DueTrigger, previous *time.Time, eventAt time.Time, zone *time.Location) string {
	candidates := []time.Time{}
	if previous != nil {
		candidates = append(candidates, *previous)
	}
	if t.Payload.LeadDays > 0 {
		candidates = append(candidates, t.FireAt.AddDate(0, 0, t.Payload.LeadDays))
	}
	if t.Payload.LeadMinutes > 0 {
		candidates = append(candidates, t.FireAt.Add(time.Duration(t.Payload.LeadMinutes)*time.Minute))
	}
	for _, was := range candidates {
		if text, changed := correction.FollowDate(t.Payload.ActionText, was, eventAt, zone); changed {
			return text
		}
	}
	return t.Payload.ActionText
}

// anchorText renders a recurrence anchor as MM-DD, or "" for none.
func anchorText(a *prospection.Anchor) string {
	if a == nil {
		return ""
	}
	return fmt.Sprintf("%02d-%02d", int(a.Month), a.Day)
}

// armReminder creates the trigger a fresh capture of the corrected date
// arms, when the unit had none armed.
func (r reminderSet) armReminder(ctx context.Context, unitID, body string, plan prospection.Plan, now time.Time) error {
	if r.tally != nil {
		r.tally.armed++
	}
	if r.dry {
		return nil
	}
	trigger := armedTrigger(r.ids.New(), &unitID, body, plan, now)
	if err := r.recordReminder(ctx, r.cause.armed,
		fmt.Sprintf("armed a reminder "+r.cause.armedFor+": %s", unitID, armRationale(plan)),
		reminderChange{UnitID: unitID, TriggerID: trigger.ID, Fields: []string{"fire_at"},
			Previous: map[string]any{"fire_at": nil}, Next: map[string]any{"fire_at": rfc3339(plan.FireAt)},
			About: rfc3339(plan.About), Immediate: plan.Immediate}, now); err != nil {
		return err
	}
	if err := r.triggers.Create(ctx, trigger); err != nil {
		return fmt.Errorf("%s: arm reminder for unit %q: %w", r.cause.op, unitID, err)
	}
	return nil
}

// cancelReminder expires t: its date is past, no instant before it is
// outside quiet hours, every lead is behind on the told day (ADR-0047), or
// another trigger carries the unit's reminder. Expired is I15's status for a trigger that will not
// fire; nothing is deleted.
func (r reminderSet) cancelReminder(ctx context.Context, unitID string, t ports.DueTrigger, plan prospection.Plan, now time.Time) error {
	if r.tally != nil {
		r.tally.cancelled++
	}
	if r.dry {
		return nil
	}
	why := r.cause.carried
	switch {
	case plan.What == prospection.ArmNothing && plan.Why == prospection.RefusalQuietHours:
		why = r.cause.quiet
	case plan.What == prospection.ArmNothing && plan.Why == prospection.RefusalCovered:
		why = r.cause.covered
	case plan.What == prospection.ArmNothing && plan.Why == prospection.RefusalLeadsBehind:
		why = "every lead left is behind on the day the event was told, and nothing rings at that moment"
	case plan.What == prospection.ArmNothing:
		why = r.cause.passed
	}
	if err := r.recordReminder(ctx, r.cause.cancelled,
		fmt.Sprintf("cancelled reminder %q of unit %q: %s", t.ID, unitID, why),
		reminderChange{UnitID: unitID, TriggerID: t.ID, Fields: []string{"status"},
			Previous: map[string]any{"status": string(ports.TriggerStatusArmed)},
			Next:     map[string]any{"status": string(ports.TriggerStatusExpired)},
			FireAt:   rfc3339(t.FireAt)}, now); err != nil {
		return err
	}
	if err := r.triggers.Expire(ctx, t.ID); err != nil {
		return fmt.Errorf("%s: cancel reminder %q: %w", r.cause.op, t.ID, err)
	}
	return nil
}

// reminderChange is the context of the three reminder rows: change-shaped,
// so /ui/activity renders previous -> next with no template of its own.
type reminderChange struct {
	UnitID    string         `json:"unit_id"`
	TriggerID string         `json:"trigger_id"`
	Fields    []string       `json:"fields"`
	Previous  map[string]any `json:"previous"`
	Next      map[string]any `json:"next"`
	About     string         `json:"about,omitempty"`
	Immediate bool           `json:"immediate,omitempty"`
	FireAt    string         `json:"fire_at,omitempty"`
}

func (r reminderSet) recordReminder(ctx context.Context, action ports.DecisionAction, rationale string, change reminderChange, now time.Time) error {
	contextJSON, err := json.Marshal(change)
	if err != nil {
		return fmt.Errorf("%s: encode %s context: %w", r.cause.op, action, err)
	}
	if err := r.log.Record(ctx, ports.Decision{ID: r.ids.New(), Action: action, Rationale: rationale, Context: contextJSON, OccurredAt: now}); err != nil {
		return fmt.Errorf("%s: record %s for trigger %q: %w", r.cause.op, action, change.TriggerID, err)
	}
	return nil
}

func rfc3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// instantText is rfc3339, or nil for an instant never recorded.
func instantText(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return rfc3339(t)
}

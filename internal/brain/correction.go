package brain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/rengo/nooma/internal/core/classify"
	"github.com/rengo/nooma/internal/core/correction"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/core/unit"
	"github.com/rengo/nooma/internal/ports"
)

// correctionRunner is the clockless worker owning the correction path
// (design D7) — no CorrectionService, no ports.Clock of its own; it
// receives now from captureRunner.at, which received it from the single
// CaptureService.Capture clock read (design D4 Layer 1, unaffected by this
// slice). 12f-i implemented applyWithPreImage/dispatchEdits (D5 Layers 1
// and 3) with only units/log/ids; 12f-ii added signals where its own
// signals.Record call is written (recordCorrectionSignal). This PR (12g)
// adds recall — design D7's full five-field struct, converged — where at's
// own referent-resolution routing first reads it (Conflicts §C7's own
// incremental-field precedent, matching captureRunner's own "rels and judge
// are this PR's own two additions").
type correctionRunner struct {
	units   ports.UnitRepo
	log     ports.DecisionLog
	signals ports.SignalRepo
	ids     ports.IDGen
	recall  *RecallService
	// triggers is where a corrected event date moves the unit's reminder
	// (I29).
	triggers ports.TriggerRepo
	// config holds the reminder preferences the followed set is armed at.
	config ports.ConfigRepo
	// llm is the capture_processing provider, which names a dated unit whose
	// correction cleared its title (ADR-0065); nil names nothing.
	llm ports.LLMProvider
}

// referentSource records how applyWithPreImage's caller resolved target's
// id, for the pre-image's own "referent" object (design D5's JSON shape).
// Source is "recall" or "explicit"; the three score fields are populated
// only on the recall path and left nil on the explicit path — a zero score
// would be a claim about a ratio nobody computed, and an absent JSON key is
// the truth (design D5).
type referentSource struct {
	Source        string
	Score         *float64
	RunnerUpScore *float64
	Margin        *float64
}

// at is design D7's own orchestration entry, and the only caller
// applyWithPreImage has left to gain: captureRunner.at's own Kind ==
// classify.KindCorrection fork (spec R1.1). It resolves a referent — an
// explicit in.ReferentID first (R1.5), the chat-path hybrid-recall gate
// otherwise (R1.6) — plans the edit (correction.PlanEdit, R1.8), and
// applies it (applyWithPreImage, R1.9/R1.10). Either resolution step can
// ask instead of deciding: no unit is touched, one correction.ambiguous row
// is written, and the returned *Correction carries Ambiguous == true for
// the caller to map onto OutcomeAsked.
func (r correctionRunner) at(ctx context.Context, in CaptureInput, c classify.Classification, explicit *unit.Unit, now time.Time) (*Correction, error) {
	target, ref, err := r.resolveReferent(ctx, in, explicit, now)
	if err != nil {
		return nil, err
	}
	if target == nil {
		return &Correction{Ambiguous: true, Why: AskReferentAmbiguous}, nil
	}

	// A text with no readable type, or one the model read as a question, a
	// remark, a refusal or a timer, carries no change (doc 02 §5 step 4,
	// I28). Only an explicit referent can reach here with either — the chat
	// path arrives only for Kind == correction — and without this the
	// content fallback below would write "when is this?" over the unit's
	// body.
	if c.Kind == nil {
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason AskReason `json:"reason"`
			UnitID string    `json:"unit_id"`
		}{Reason: AskUnclassifiable, UnitID: target.ID}); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Ambiguous: true, Why: AskUnclassifiable}, nil
	}
	if !correction.IsEdit(*c.Kind) {
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason AskReason `json:"reason"`
			UnitID string    `json:"unit_id"`
			Kind   string    `json:"kind"`
		}{Reason: AskNotAnEdit, UnitID: target.ID, Kind: string(*c.Kind)}); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Ambiguous: true, Why: AskNotAnEdit}, nil
	}

	// **An added lead keeps the item's reminders** (I44, ADR-0045): "también
	// 1 hora antes" joins the leads the item has instead of replacing them.
	if c.ReminderLeadsAdd && c.ReminderLeadsMinutes != nil {
		current, err := r.currentLeads(ctx, *target)
		if err != nil {
			return nil, err
		}
		c.ReminderLeadsMinutes = prospection.AddEventLeads(current, c.ReminderLeadsMinutes)
	}
	plan, ok := correction.PlanEdit(c, *target, now.Location())
	if !ok {
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason AskReason `json:"reason"`
			UnitID string    `json:"unit_id"`
		}{Reason: AskPlanAmbiguous, UnitID: target.ID}); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Ambiguous: true, Why: AskPlanAmbiguous}, nil
	}
	// A correction is a patch (doc 02 §5 step 4, I30): content alone may
	// replace the body only while it still states the instant the unit
	// keeps. Otherwise it is the utterance standing in for the unit, or a
	// body that would disagree with its own date — ask.
	if v, isContent := plan[0].Content(); isContent && !correction.KeepsInstant(v, *target, now.Location()) {
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason AskReason `json:"reason"`
			UnitID string    `json:"unit_id"`
		}{Reason: AskContentLosesDate, UnitID: target.ID}); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Ambiguous: true, Why: AskContentLosesDate}, nil
	}
	// New text beside a new date is the model's rewrite of the unit it was
	// shown (PlanEdit). It was shown that unit only on the explicit path,
	// and only holds if the unit has not changed since; on the chat path
	// the referent is found after the model answered, so its text is the
	// utterance's, not the unit's — the date alone is the edit, and the
	// body follows it (CarryText).
	if len(plan) > 1 && (explicit == nil || explicit.Content != target.Content) {
		if _, isContent := plan[1].Content(); isContent {
			plan = append(plan[:1:1], plan[2:]...)
		}
	}
	// Leads count back from a time of day, so they apply only to an event that
	// has one after this correction, and only within what a preference may hold
	// (I40). Otherwise nothing is written and the answer says so.
	if !leadsApply(plan, *target, now.Location()) {
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason AskReason `json:"reason"`
			UnitID string    `json:"unit_id"`
		}{Reason: AskLeadsNotSet, UnitID: target.ID}); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Ambiguous: true, Why: AskLeadsNotSet}, nil
	}

	// A moved date carries the body that states it (doc 02 §5 step 4, I29).
	// now's zone is the user's: the frame the body was most likely written
	// in.
	// The title follows the body (spec R12). The model's title is its answer for
	// the unit only when the correction prompt showed it this very unit.
	plan = correction.WithTitle(plan, c, *target, explicit != nil && explicit.Content == target.Content)

	plan = correction.CarryText(plan, *target, now.Location())
	wanted := plan

	// A correction the unit already satisfies changes nothing: no pre-image
	// row, no edit, no learning signal. The reminder step still runs, since
	// repeating a correction is how a reminder a failed step left behind is
	// repaired (I29), and it decides from what is armed now.
	plan = correction.Changes(plan, *target)
	if len(plan) == 0 {
		if err := r.followReminder(ctx, *target, wanted, c.InterruptLevel, datesAreDayOnly(c), now); err != nil {
			return nil, err
		}
		return &Correction{UnitID: target.ID, Unchanged: true}, nil
	}
	if err := r.applyWithPreImage(ctx, *target, plan, ref, c.InterruptLevel, datesAreDayOnly(c), now); err != nil {
		return nil, err
	}

	// A title the correction cleared left a dated unit with no name, and a reply
	// would then say its content beside its day (ADR-0065 point 1): name it
	// against its new body. A provider failure, an unusable answer or a failed title
	// write leaves it cleared, as before; a failed log row or reminder rewrite after
	// the title is written returns an error and the title stays.
	if after := edited(*target, plan); clearsTheTitle(plan) && dated(after) {
		if _, err := r.nameUnit(ctx, after, ports.ActionCorrectionTitleNamed, now); err != nil {
			return nil, err
		}
	}

	out := &Correction{UnitID: target.ID}
	for _, e := range plan {
		out.Fields = append(out.Fields, e.Field())
		if v, ok := e.EventAt(); ok {
			out.MovedTo, out.MovedToDayOnly = movedTo(v, c.EventAtDayOnly, now)
		} else if v, ok := e.DueAt(); ok {
			out.MovedTo, out.MovedToDayOnly = movedTo(v, c.DueAtDayOnly, now)
		} else if _, ok := e.ReminderLeads(); ok {
			// leadsApply let leads through only with an event_at, and a moved
			// one comes first in the plan.
			out.About = target.EventAt.In(now.Location())
			if out.MovedTo != nil {
				out.About = *out.MovedTo
			}
			if out.Reminders, err = r.reminderTimes(ctx, target.ID, now); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// currentLeads is the leads target is reminded at now: its own, else every
// lead its armed one-shot reminders serve, the asked one apart: an asked ring
// stays the asked reminder (ADR-0031), which the re-plan keeps on its own.
func (r correctionRunner) currentLeads(ctx context.Context, target unit.Unit) ([]int, error) {
	if target.ReminderLeads != nil {
		return target.ReminderLeads, nil
	}
	armed, err := r.triggers.ArmedForUnit(ctx, target.ID)
	if err != nil {
		return nil, fmt.Errorf("correction: read reminders of unit %q: %w", target.ID, err)
	}
	var out []int
	for _, t := range armed {
		if t.RecurrenceRule == nil && !t.Payload.Asked {
			out = append(out, t.Payload.UserLeadsMinutes...)
		}
	}
	return out, nil
}

// leadsApply reports whether plan's leads, if it sets any, can apply to target:
// an event whose event_at, after plan, has a time of day, and leads a
// preference may hold.
func leadsApply(plan []correction.Edit, target unit.Unit, zone *time.Location) bool {
	at := target.EventAt
	var leads []int
	set := false
	for _, e := range plan {
		if v, ok := e.EventAt(); ok {
			at = &v
		}
		if v, ok := e.ReminderLeads(); ok {
			leads, set = v, true
		}
	}
	return !set || target.Type == unit.TypeEvent && at != nil && prospection.TimedEvent(*at, zone) && prospection.ValidEventLeads(leads)
}

// reminderTimes is when the unit's armed one-shot reminders ring, earliest
// first, in the user's zone (now's).
func (r correctionRunner) reminderTimes(ctx context.Context, unitID string, now time.Time) ([]time.Time, error) {
	armed, err := r.triggers.ArmedForUnit(ctx, unitID)
	if err != nil {
		return nil, fmt.Errorf("correction: read reminders of unit %q: %w", unitID, err)
	}
	var out []time.Time
	for _, t := range armed {
		if t.RecurrenceRule == nil {
			out = append(out, t.FireAt.In(now.Location()))
		}
	}
	slices.SortFunc(out, time.Time.Compare)
	return out, nil
}

// datesAreDayOnly is whether the instant c names is a bare date.
func datesAreDayOnly(c classify.Classification) bool {
	return c.EventAt != nil && c.EventAtDayOnly || c.DueAt != nil && c.DueAtDayOnly
}

// movedTo is the instant a correction moved its unit to, in the user's zone
// (now's), for the reply to name.
func movedTo(at time.Time, dayOnly bool, now time.Time) (*time.Time, bool) {
	local := at.In(now.Location())
	return &local, dayOnly
}

// resolveReferent is R1.5/R1.6's own fork: an explicit referent wins
// wherever the caller named one — captureRunner already read it with
// explicitReferent, before classifying against it (I30) — and recall does
// not run at all when it does (design D7's "an instrumented index that
// fails the test if queried proves it" — r.recall.ScoredFor is simply never
// called on this branch).
//
// Otherwise it runs r.recall.ScoredFor(ctx, in.Text) — the raw text, D9's
// forced argument — and gates the result through correction.Referent at
// ReferentMargin. ScoredFor's own join already resolves scores against
// only the LIVE candidates (LiveByIDs, before the ratio is ever computed —
// design D2/D9, closing 12b's own ordering debt): the candidate slice this
// method hands to correction.Referent already excludes every non-live
// scorer, so the ratio Referent computes is the ratio over the survivors,
// never recomputed by this method itself. A nil target with a nil error
// means the gate asked; the caller records that outcome.
//
// explicit was read before the classify call, to show it to the model; it
// is read again here because that call can be long, and the pre-image,
// the echo test and the carried text must see the unit the edit lands on.
func (r correctionRunner) resolveReferent(ctx context.Context, in CaptureInput, explicit *unit.Unit, now time.Time) (*unit.Unit, referentSource, error) {
	if explicit != nil {
		u, err := r.explicitReferent(ctx, explicit.ID)
		if err != nil {
			return nil, referentSource{}, err
		}
		// Named by the caller, or by a letter of the chat the model was shown.
		source := "explicit"
		if in.ReferentID == "" {
			source = "conversation"
		}
		return &u, referentSource{Source: source}, nil
	}

	scored, _, err := r.recall.ScoredFor(ctx, in.Text)
	if err != nil {
		return nil, referentSource{}, fmt.Errorf("correction: resolve referent: %w", err)
	}
	// scoredToFused (consolidate.go) is this mapping's one implementation,
	// shared rather than copied — connect's own candidate search (design
	// §7.1, m2c PR 9) is its second caller.
	cands, byID := scoredToFused(scored)

	id, ok := correction.Referent(cands, correction.ReferentMargin)
	if !ok {
		type scoredCand struct {
			ID    string  `json:"id"`
			Score float64 `json:"score"`
		}
		ctxCands := make([]scoredCand, len(cands))
		for i, c := range cands {
			ctxCands[i] = scoredCand{ID: c.ID, Score: c.Score}
		}
		if err := r.recordAmbiguousDecision(ctx, now, struct {
			Reason     AskReason    `json:"reason"`
			Candidates []scoredCand `json:"candidates"`
		}{Reason: AskReferentAmbiguous, Candidates: ctxCands}); err != nil {
			return nil, referentSource{}, err
		}
		return nil, referentSource{}, nil
	}

	target := byID[id]
	margin := correction.ReferentMargin
	score := cands[0].Score
	ref := referentSource{Source: "recall", Score: &score, Margin: &margin}
	if len(cands) > 1 {
		runnerUp := cands[1].Score
		ref.RunnerUpScore = &runnerUp
	}
	return &target, ref, nil
}

// explicitReferent reads the unit a caller named. An unknown id is an
// error, never a silent fallback to recall (R1.5's own MUST — a fallback
// would defeat the caller's explicit intent).
func (r correctionRunner) explicitReferent(ctx context.Context, id string) (unit.Unit, error) {
	u, err := r.units.ByID(ctx, id)
	if errors.Is(err, ports.ErrUnitNotFound) {
		return unit.Unit{}, fmt.Errorf("correction: resolve explicit referent %q: %w: %w", id, ErrUnknownReferent, err)
	}
	if err != nil {
		return unit.Unit{}, fmt.Errorf("correction: resolve explicit referent %q: %w", id, err)
	}
	return u, nil
}

// recordAmbiguousDecision writes design D2/D3's ask row
// (ports.ActionCorrectionAmbiguous): a decision with no vault effect — the
// referent gate or the edit plan asked instead of picking. Shares
// captureRunner.recordOrphanDecision's shape (a rationale plus a context
// value) for the same reason: neither call site has a unit or a full
// classification to embed, only a reason and, on the referent path, the
// candidates that made the gate ask.
func (r correctionRunner) recordAmbiguousDecision(ctx context.Context, now time.Time, ctxValue any) error {
	contextJSON, err := json.Marshal(ctxValue)
	if err != nil {
		return fmt.Errorf("correction: encode ambiguous decision context: %w", err)
	}

	d := ports.Decision{
		ID:         r.ids.New(),
		Action:     ports.ActionCorrectionAmbiguous,
		Rationale:  "correction could not resolve unambiguously — no unit was edited",
		Context:    contextJSON,
		OccurredAt: now,
	}
	if err := r.log.Record(ctx, d); err != nil {
		return fmt.Errorf("correction: record ambiguous decision: %w", err)
	}
	return nil
}

// applyWithPreImage is the ONLY path in this package to a ports.UnitRepo
// Update* method — design D5 Layer 1, ADR-0016's ordering made structural.
// The pre-image row is written first; if that write fails, no Update* call
// runs at all (ADR-0016: "The row is written first. If it fails, the UPDATE
// does not happen"). Layer 2's AST guard (test/conformance) mechanizes both
// halves of this door: no Update* call exists outside dispatchEdits, and
// recordPreImage's own call appears strictly before dispatchEdits's.
//
// One pre-image row covers the whole plan: the one field PlanEdit chose
// and, when a moved date carries the body, the content edit CarryText
// derived from it (I29).
//
// Once every edit has landed, applyWithPreImage writes the R1.10/design D6
// learning signal — never before, and never when either the pre-image
// write or an edit failed (D6: "a signal for an edit that failed would
// teach a future learning pass from an event that did not occur").
//
// Between the edits and the signal, the unit's reminder follows the new
// date (followReminder, I29). The repositories share no transaction, so a
// reminder step that fails leaves a partial state, stated rather than
// hidden: the unit holds the new date, its reminder is unmoved or (with
// several) partly moved, the caller gets the error, and no signal is
// written. Repeating the correction repairs it: the plan is the same,
// Follow decides from what is armed now, and the reminder's text is
// rewritten from the trigger's own instant (followTriggerText).
func (r correctionRunner) applyWithPreImage(ctx context.Context, target unit.Unit, plan []correction.Edit, ref referentSource, interruptLevel *float64, dayOnly bool, now time.Time) error {
	decisionID, err := r.recordPreImage(ctx, target, plan, ref, now)
	if err != nil {
		return err // ADR-0016: the edit does not happen
	}
	if err := r.dispatchEdits(ctx, target.ID, plan, now); err != nil {
		return err // D6: no signal for a correction that did not land
	}
	if err := r.followReminder(ctx, target, plan, interruptLevel, dayOnly, now); err != nil {
		return err
	}
	return r.recordCorrectionSignal(ctx, target.ID, plan, decisionID, now)
}

// recordPreImage writes ADR-0016's pre-image: one decision_log row
// (ports.ActionCorrectionApplied) whose context carries the target unit's
// id, the field(s) about to change, their previous and next values (keyed
// by column name, per design D5's JSON shape), and how the referent was
// resolved. It returns the written row's id, which recordCorrectionSignal
// links back to via its own context.decision_id (design D6).
func (r correctionRunner) recordPreImage(ctx context.Context, target unit.Unit, plan []correction.Edit, ref referentSource, now time.Time) (string, error) {
	fields := make([]string, 0, len(plan))
	previous := make(map[string]any, len(plan))
	next := make(map[string]any, len(plan))

	for _, e := range plan {
		f := string(e.Field())
		fields = append(fields, f)
		switch e.Field() {
		case correction.FieldContent:
			previous[f] = target.Content
			v, _ := e.Content()
			next[f] = v
		case correction.FieldEventAt:
			previous[f] = target.EventAt
			v, _ := e.EventAt()
			next[f] = v
		case correction.FieldDueAt:
			previous[f] = target.DueAt
			v, _ := e.DueAt()
			next[f] = v
		case correction.FieldTitle:
			// An absent title is null in the pre-image, not an empty string.
			v, _ := e.Title()
			previous[f], next[f] = nullIfEmpty(target.Title), nullIfEmpty(v)
		case correction.FieldReminderLeads:
			// Leads the unit never had (it followed the preferences) are null.
			v, _ := e.ReminderLeads()
			previous[f], next[f] = target.ReminderLeads, v
		}
	}

	contextJSON, err := json.Marshal(struct {
		UnitID   string         `json:"unit_id"`
		Fields   []string       `json:"fields"`
		Previous map[string]any `json:"previous"`
		Next     map[string]any `json:"next"`
		Referent struct {
			Source        string   `json:"source"`
			Score         *float64 `json:"score,omitempty"`
			RunnerUpScore *float64 `json:"runner_up_score,omitempty"`
			Margin        *float64 `json:"margin,omitempty"`
		} `json:"referent"`
	}{
		UnitID:   target.ID,
		Fields:   fields,
		Previous: previous,
		Next:     next,
		Referent: struct {
			Source        string   `json:"source"`
			Score         *float64 `json:"score,omitempty"`
			RunnerUpScore *float64 `json:"runner_up_score,omitempty"`
			Margin        *float64 `json:"margin,omitempty"`
		}{Source: ref.Source, Score: ref.Score, RunnerUpScore: ref.RunnerUpScore, Margin: ref.Margin},
	})
	if err != nil {
		return "", fmt.Errorf("correction: encode pre-image context: %w", err)
	}

	d := ports.Decision{
		ID:         r.ids.New(),
		Action:     ports.ActionCorrectionApplied,
		Rationale:  fmt.Sprintf("correction about to write %v to unit %q; previous values recorded before the edit", fields, target.ID),
		Context:    contextJSON,
		OccurredAt: now,
	}
	if err := r.log.Record(ctx, d); err != nil {
		return "", fmt.Errorf("correction: record pre-image for unit %q: %w", target.ID, err)
	}
	return d.ID, nil
}

// dispatchEdits applies plan's edits to id, one ports.UnitRepo Update* call
// per plan entry — a total switch over correction.Field, each arm reading
// the accessor named after the column its method writes (design D3's
// crossed-wiring argument). This is the ONLY function in this package
// permitted to call UpdateContent/UpdateEventAt/UpdateDueAt/UpdateTitle — design D5
// Layer 2's AST guard enforces that no other call site exists anywhere
// under internal/ outside internal/store/**/internal/ports/**.
func (r correctionRunner) dispatchEdits(ctx context.Context, id string, plan []correction.Edit, now time.Time) error {
	for _, e := range plan {
		switch e.Field() {
		case correction.FieldContent:
			v, _ := e.Content()
			if err := r.units.UpdateContent(ctx, id, v, now); err != nil {
				return fmt.Errorf("correction: update content for unit %q: %w", id, err)
			}
		case correction.FieldEventAt:
			v, _ := e.EventAt()
			if err := r.units.UpdateEventAt(ctx, id, v, now); err != nil {
				return fmt.Errorf("correction: update event_at for unit %q: %w", id, err)
			}
		case correction.FieldDueAt:
			v, _ := e.DueAt()
			if err := r.units.UpdateDueAt(ctx, id, v, now); err != nil {
				return fmt.Errorf("correction: update due_at for unit %q: %w", id, err)
			}
		case correction.FieldTitle:
			v, _ := e.Title()
			if err := r.units.UpdateTitle(ctx, id, v, now); err != nil {
				return fmt.Errorf("correction: update title for unit %q: %w", id, err)
			}
		case correction.FieldReminderLeads:
			v, _ := e.ReminderLeads()
			if err := r.units.UpdateReminderLeads(ctx, id, v, now); err != nil {
				return fmt.Errorf("correction: update reminder_leads for unit %q: %w", id, err)
			}
		default:
			return fmt.Errorf("correction: unknown edit field %q for unit %q", e.Field(), id)
		}
	}
	return nil
}

// recordCorrectionSignal writes spec R1.10's learning_signals row — design
// D6's fields, decided rather than defaulted: Type = correction,
// TargetKind = unit, TargetID = id, Valence = negative (doc 02 §4 calls an
// explicit user correction "the strongest learning signal", the opposite of
// the neutral "no information" a signal's zero value would otherwise read
// as), DecisionAction left nil rather than guessed — decision_log carries
// no unit index, so which prior decision this corrects is undiscoverable
// here, and Magnitude left nil since no document defines a scale for it
// (M5's own column). Context carries {unit_id, fields, decision_id}, where
// decision_id names the accompanying correction.applied row recordPreImage
// already wrote — the real link M5 can follow.
//
// Only applyWithPreImage calls this, and only after dispatchEdits has
// already succeeded: a signal for a correction that did not land would
// teach a future learning pass from an event that did not occur (D6).
func (r correctionRunner) recordCorrectionSignal(ctx context.Context, id string, plan []correction.Edit, decisionID string, now time.Time) error {
	fields := make([]string, 0, len(plan))
	for _, e := range plan {
		fields = append(fields, string(e.Field()))
	}

	contextJSON, err := json.Marshal(struct {
		UnitID     string   `json:"unit_id"`
		Fields     []string `json:"fields"`
		DecisionID string   `json:"decision_id"`
	}{UnitID: id, Fields: fields, DecisionID: decisionID})
	if err != nil {
		return fmt.Errorf("correction: encode signal context for unit %q: %w", id, err)
	}

	targetKind := ports.TargetKindUnit
	s := ports.Signal{
		ID:         r.ids.New(),
		Type:       ports.SignalCorrection,
		Valence:    ports.ValenceNegative,
		TargetKind: &targetKind,
		TargetID:   &id,
		Context:    contextJSON,
		OccurredAt: now,
	}
	if err := r.signals.Record(ctx, s); err != nil {
		return fmt.Errorf("correction: record signal for unit %q: %w", id, err)
	}
	return nil
}

// nullIfEmpty is s, or nil when s is empty, so a pre-image shows an absent title
// as null.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

package brain

import (
	"errors"
	"time"

	"github.com/rengo/nooma/internal/core/classify"
	"github.com/rengo/nooma/internal/core/correction"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/core/unit"
	"github.com/rengo/nooma/internal/ports"
)

// CaptureInput is what a caller hands to CaptureService.Capture — the "in"
// design D4's pipeline diagram threads through every step.
//
// Text and Channel are both the caller's facts, not core's: BuildPrompt
// renders Text verbatim (design D4), and Channel becomes classify.ToUnit's
// source parameter (conflict C10.1) — units.source is NOT NULL and its
// column DEFAULT never fires, because the repository always passes the
// field explicitly. Hardcoding a channel inside core would be silently
// wrong the day a capture arrives from somewhere other than chat; naming it
// here, at the one place that actually knows it, is what keeps that from
// happening.
type CaptureInput struct {
	// Text is the raw message text to classify.
	Text string
	// Channel is where this capture came from (e.g. "chat", "telegram"),
	// and becomes the persisted unit's Source.
	Channel string
	// ReferentID is an optional explicit target-unit id. When non-empty the
	// capture IS a correction of that unit, whatever type the
	// classification gives the text (doc 02 §5 step 4, I28): no unit is
	// persisted, nothing is armed, no check-in is resolved. It also wins
	// over chat-path referent resolution outright: recall does not run at
	// all, and an id naming no existing unit fails the correction rather
	// than falling back to recall (m1c spec R1.5, design D7).
	ReferentID string
	// Conversation is the chat this message arrived in. When set, and with
	// no ReferentID, the message is read in its recent conversation
	// (ADR-0036); empty for a capture from anywhere but a chat.
	Conversation ports.ConversationID
	// Voice says Text is a voice note's transcript (ADR-0062): it is read
	// exactly as typed text, and the trail records where it came from.
	Voice bool
}

// CaptureOutcome is the closed vocabulary of every way a capture can end —
// design D8, replacing the prior Stored bool (C7): keeping both would give
// one fact two sources that could disagree. AllCaptureOutcomes lets a
// caller (13b's HTTP status mapping) build a total switch that fails loudly
// the day a member is added without a mapping.
type CaptureOutcome string

const (
	OutcomeStored CaptureOutcome = "stored" // a unit was persisted
	OutcomeArmed  CaptureOutcome = "armed"  // a timer or trigger was armed — never a unit (I04)
	// OutcomeArmRefused: the capture asked for a nudge and could not get
	// one — an undated timer, or a date already behind us.
	OutcomeArmRefused CaptureOutcome = "arm_refused"
	// OutcomeConversed: a chitchat, answered by the chat task
	// (ADR-0021). It replaces half of the retired "discarded", which said
	// only that nothing was stored — true of this too, and not the part
	// the person is waiting to hear.
	OutcomeConversed CaptureOutcome = "conversed"
	// OutcomeOutOfScope: the person asked for something Nooma does not
	// do. The other half of the retired "discarded", and separate from
	// OutcomeConversed for the reason ADR-0021 gives: this one must never
	// be answered by a model, because a model answers it with a promise.
	OutcomeOutOfScope CaptureOutcome = "out_of_scope"
	OutcomeRecalled   CaptureOutcome = "recalled"  // a recall, answered
	OutcomeCorrected  CaptureOutcome = "corrected" // a correction, applied
	OutcomeAsked      CaptureOutcome = "asked"     // a correction whose referent or plan was ambiguous
	// OutcomeTimers: a list or a cancel of the live timers, answered
	// (ADR-0051). Nothing is stored; a cancel moves one timer to cancelled.
	OutcomeTimers CaptureOutcome = "timers"
)

// AllCaptureOutcomes returns a fresh slice holding every CaptureOutcome, in
// the order the constants above declare them — a function, not an exported
// var, for the same mutability reason ports.AllDecisionActions is one.
func AllCaptureOutcomes() []CaptureOutcome {
	return []CaptureOutcome{
		OutcomeStored, OutcomeArmed, OutcomeArmRefused,
		OutcomeConversed, OutcomeOutOfScope,
		OutcomeRecalled, OutcomeCorrected, OutcomeAsked, OutcomeTimers,
	}
}

// CaptureResult is what CaptureService.Capture returns — a tagged union
// over Outcome (design D8): only the fields naming that outcome are ever
// populated; every other field stays its zero value.
type CaptureResult struct {
	// Outcome names which of the eight ways this capture ended — the one
	// field every caller switches on.
	Outcome CaptureOutcome

	// Language is what language to answer this capture in — the
	// classification's own reading of the message, already resolved
	// against classify.Fallback() so a renderer never handles nil
	// (ADR-0022).
	//
	// It belongs beside Outcome rather than inside one of the pointers
	// below because it is true of every outcome: a refusal, a recall and
	// a stored capture are all answered, and all in the same language.
	Language classify.Language

	// At is the instant the capture read from the clock, the one every row it
	// wrote carries; a chat records its turns at it (ADR-0036).
	At time.Time

	// Reply is the model's own answer to a chitchat, or the question it wrote
	// for a follow-up it could not place (OutcomeAsked, AskReferentUnclear).
	// For Outcome == OutcomeConversed, and **empty on that outcome means the
	// chat task did not answer** — a provider outage, or a completion that
	// came back blank. That is not a second outcome: nothing was going to
	// be stored either way, so an outage loses nothing and the capture is
	// not a failure (doc 02 §5's product rule). It is a real state a
	// renderer must handle, which is why it is documented here rather than
	// left for a renderer to discover, and why RenderReply carries an
	// explicit branch for it instead of falling through to an empty
	// message.
	Reply string

	// UnitID is the ID of the unit this capture persisted. Set only for
	// Outcome == OutcomeStored.
	UnitID string
	// Embedded reports whether this capture's embedding was written.
	// False means the unit is persisted and lexically findable but not yet
	// semantically searchable — design D8's accepted, named gap: a local
	// embedding-provider or store outage degrades the index, it does not
	// refuse the capture (doc 02 §5's product rule). Set only for
	// Outcome == OutcomeStored.
	Embedded bool
	// Candidates holds the ids RecallService found for this capture's own
	// unit, in the RRF-fused, I02-filtered order design D5 produces — the
	// just-persisted unit's own id is never among them (spec R4.4's own
	// MUST). Set only for Outcome == OutcomeStored; empty, never nil, when
	// embedding did not happen or recall found nothing.
	Candidates []string

	// DueInDigest is the due day, in the capture's zone, of a stored task that
	// arms nothing and whose day's digest is still ahead
	// (prospection.DueDayAhead): the reply names it and that morning's
	// digest (doc 02 §7). Nil for anything else.
	DueInDigest *time.Time
	// DueInDigestTimed reports that the task was told with a time of day,
	// read off the classification's own shape (DueAtDayOnly) rather than
	// guessed from midnight: the reply names that hour beside the day.
	DueInDigestTimed bool

	// NotArmedFor is the instant of a stored event nobody asked about that
	// arms nothing because every lead was behind when it was told
	// (prospection.RefusalLeadsBehind, ADR-0047) or only night is left before
	// it (prospection.RefusalQuietHours, ADR-0030 point 4): the reply names it
	// and promises no ring. Nil for anything else.
	NotArmedFor *time.Time

	// Armed names what this capture armed. Set only for
	// Outcome == OutcomeArmed.
	Armed *Armed

	// ArmRefused names why a capture that asked for a nudge did not get
	// one. Set for Outcome == OutcomeArmRefused, and for OutcomeStored when
	// the user asked to be reminded of the kept unit and nothing was armed.
	ArmRefused *ArmRefused

	// Recalled holds the units RecallService.ForText found for a
	// `recall`-classified capture (spec R2.3, design D9), in fused order.
	// Set only for Outcome == OutcomeRecalled; never persists a unit.
	Recalled []unit.Unit

	// Correction names how a correction resolved, or why it could not. Set
	// only for Outcome == OutcomeCorrected or Outcome == OutcomeAsked.
	Correction *Correction

	// Timers is what a list or a cancel of the live timers answered. Set only
	// for Outcome == OutcomeTimers.
	Timers *TimersAnswer
}

// Armed is what CaptureResult carries when a capture armed something
// instead of persisting a unit — a timer or a trigger, never both, and
// never a unit (I04, doc 02 §8's own bold sentence).
//
// It replaces the Deferred value this capture path used to return, and the
// difference is the whole of m3b: the refusal said "not yet", this says
// what was scheduled and when.
type Armed struct {
	// What names which of prospection.Arm's armaments was created — a
	// typed value, not a bare string, for the reason every closed
	// vocabulary in this codebase is typed.
	What prospection.Armament
	// ID is the created timers or triggers row's own id, so a caller can
	// name the thing it just scheduled.
	ID string
	// FireAt is when it will fire — the Plan's own instant, not a
	// re-derivation.
	FireAt time.Time
	// About is what it is about: the appointment, the deadline, the next
	// birthday. Carried separately because a reply that names FireAt
	// answers a question nobody asked — the two differ whenever a lead
	// time or a clamp moved the firing, which for a dated event is most
	// of the time.
	About time.Time
	// Immediate says the nudge goes out now rather than at some remove
	// from About — the plan's own fact, not a re-derivation from the two
	// instants above, which would read a gap of hours and describe a
	// reminder arriving "the day before" when it arrives at once.
	Immediate bool
	// Later are the fire instants of an event's further reminders, in
	// order, after the earliest one FireAt names (ADR-0029).
	Later []time.Time
	// DayOnly says About is a day alone, not a moment: the reply names the
	// day and the hour it rings on it, never a lead (ADR-0031 point 7).
	DayOnly bool
	// OwnLeads are the event's own leads, in minutes, the ones its message
	// named (I44, ADR-0045), nil otherwise: the reply names the rings as the
	// user said them ("1 hora antes"), not as the preferences' are named.
	OwnLeads []int
	// Rule and Anchor are a recurring reminder's, so the reply says when it
	// rings every time (ADR-0031 point 7); zero for any other arming.
	Rule   prospection.Rule
	Anchor prospection.Anchor
	// Already says nothing was armed: a remind-me named a recurring reminder
	// that already reminds of itself. ID, Rule and Anchor are its live
	// trigger's, About the occurrence it rings for and FireAt when it actually
	// rings, which the night or a pass not yet run can move.
	Already bool
}

// ArmRefused is what CaptureResult carries when a capture classified as
// something armable but could not be armed — an undated timer, or one
// whose instant is already behind us.
//
// It is a distinct outcome rather than a discard because the two are
// different facts: discarding says "nothing worth keeping", and this says
// "you asked for a reminder and I could not set it". Reusing OutcomeStored
// is not available either — I04 forbids the unit — so without this the
// capture has nothing truthful left to answer, which is how it came to
// fail outright instead.
type ArmRefused struct {
	// Why is prospection's own refusal vocabulary, typed rather than a
	// bare string.
	Why prospection.Refusal
	// Message is the caller-visible sentence, in plain words. A caller
	// renders this directly; it is never a technical error message.
	Message string
}

// Correction is what CaptureResult carries for the Corrected and Asked
// outcomes (design D8) — capture's own account of how a correction
// resolved, or why it could not.
type Correction struct {
	// UnitID is the referent unit's id. Empty when Outcome is Asked because
	// the referent itself could not be resolved (R1.6); set when Outcome is
	// Asked because a referent resolved but its edit plan was ambiguous
	// (R1.8); always set when Outcome is Corrected.
	UnitID string
	// Fields names the columns PlanEdit wrote, in order. Empty for Asked.
	Fields []correction.Field
	// MovedTo is the instant an applied correction moved the unit's event_at
	// or due_at to, in the user's zone, and MovedToDayOnly whether it is a day
	// alone; nil when no date moved. The reply names it (I40).
	MovedTo        *time.Time
	MovedToDayOnly bool
	// Reminders are when the event's armed reminders ring after a correction
	// that set its leads, earliest first, in the user's zone; empty when none is
	// left before the event. The reply names them (I40).
	Reminders []time.Time
	// About is the event instant Reminders are before, in the user's zone.
	About time.Time
	// Rings is when the asked unit this correction moved, or armed for the first
	// time, now rings; nil when the unit is not asked. A Ring whose None is set
	// says no ring is left, and why. The reply says either (client rulings of
	// 2026-12-02 and 2026-12-03).
	Rings *Ring
	// Closed is the name (title, else content) of the task a chat follow-up
	// said was done and that this capture closed (ADR-0040); empty otherwise.
	// NothingClosed is a done that closed nothing: the reply says so rather
	// than confirm it.
	Closed        string
	NothingClosed bool
	// Unchanged is true for a correction that found the unit already
	// holding everything it said: nothing was written or recorded as a
	// change, Fields is empty, and the answer says so.
	Unchanged bool
	// Ambiguous is true for the ask-shaped outcome — captureRunner's own
	// Kind == correction fork reads this to choose OutcomeAsked over
	// OutcomeCorrected, rather than re-deriving it.
	Ambiguous bool
	// Why names which ask this is, set exactly when Ambiguous is true. A
	// renderer tells the user what to do next from it, and it is the same
	// string the correction.ambiguous row's context carries as "reason".
	Why AskReason
}

// Ring is every reminder an asked unit has armed after a correction moved its
// instant, in the user's zone: the earliest, At, and the Later ones, the instant
// they are About, whether it is a day alone and whether the earliest goes at once.
// An event carries its own leads beside the asked one, and the reply names them all
// as a capture's does (Event, OwnLeads); a task has the asked one alone.
type Ring struct {
	At        time.Time
	Later     []time.Time
	About     time.Time
	DayOnly   bool
	Immediate bool
	OwnLeads  []int
	Event     bool
	// None is why no reminder is left, when none is: the instant is behind
	// (prospection.RefusalAlreadyPast), or every lead is behind and a correction
	// rings nothing at once (RefusalLeadsBehind, RefusalTooLate). Empty for a Ring
	// that rings. An asked ring is exempt from the night, so that is never the reason.
	// For a day alone corrected to today, DayOnly is set and At is the day's reminder
	// instant (its date-only hour), which has gone by, whichever reason the plan has.
	None prospection.Refusal
	// Never is set with None when the unit had no reminder at any status before the
	// correction (a request refused, then corrected): the reply cannot say Nooma can
	// no longer remind a person it never could.
	Never bool
}

// ErrUnknownReferent reports a capture whose explicit referent names no
// unit. It is the caller's mistake rather than the server's, so an adapter
// answers it as not-found (fix-unit-correction-form R4); every other
// capture error stays an internal one.
var ErrUnknownReferent = errors.New("no unit has that id")

// AskReason is the closed vocabulary of why a correction asked instead of
// editing (fix-unit-correction-form design §4).
type AskReason string

const (
	// AskReferentAmbiguous: the chat-path gate could not pick the unit.
	AskReferentAmbiguous AskReason = "referent_ambiguous"
	// AskPlanAmbiguous: the unit is known, but the text named two dates or
	// nothing to write (correction.PlanEdit).
	AskPlanAmbiguous AskReason = "plan_ambiguous"
	// AskNotAnEdit: the unit is known, but the model read the text as a
	// question, a remark, a refusal or a timer (correction.IsEdit).
	AskNotAnEdit AskReason = "not_an_edit"
	// AskUnclassifiable: the unit is known, but the classification came
	// back with no readable type (classify.Decode degraded it to none), so
	// nothing says the text is a change at all.
	AskUnclassifiable AskReason = "unclassifiable"
	// AskContentLosesDate: the unit is known, but the only thing to write
	// was new content that no longer states the date and time the unit
	// still holds — writing it would replace the unit with the utterance,
	// or leave the body and the date disagreeing (I30).
	AskContentLosesDate AskReason = "content_loses_date"
	// AskReferentUnclear: a chat follow-up corrects an item of the recent
	// conversation and the model could not tell which, so it asked in its
	// own words, carried in CaptureResult.Reply (ADR-0036).
	AskReferentUnclear AskReason = "referent_unclear"
	// AskLeadsNotSet: the message set reminder leads for a unit they cannot
	// apply to (not an event with a time of day), or leads outside what a
	// preference may hold; nothing was changed (I40).
	AskLeadsNotSet AskReason = "leads_not_set"
)

// TimersAnswer is what a list or a cancel of the live timers answered
// (Outcome == OutcomeTimers, ADR-0051). Listed is the numbered list the prompt
// showed, soonest first, for a list or a which question; More counts the live
// timers past it. Cancelled is the one a cancel moved to cancelled. Which is a
// cancel that named no listed timer, and Gone one whose timer was no longer
// pending when the cancel reached it. With nothing set and nothing cancelled,
// none is set.
type TimersAnswer struct {
	Listed    []ListedTimer
	More      int
	Cancelled *ListedTimer
	Which     bool
	Gone      bool
}

// ListedTimer is one live timer as a chat answer names it.
type ListedTimer struct {
	ID     string
	FireAt time.Time
	// Text is what it says when it rings, nil for a generic nudge.
	Text *string
}

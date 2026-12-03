package ports

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// DecisionAction names the bucket a decision_log row belongs to — doc
// 02 §11's "glass box": "ONE table for all modules (action, rationale,
// context JSON, occurred_at). Every automatic decision with an effect is
// recorded with its reasoning."
//
// A defined string type with a closed vocabulary, following unit.Status's
// pattern (internal/core/unit/status.go): Action cannot be a bare literal
// at a call site, the whole vocabulary is greppable across Go and SQL, and
// each value below is exactly what migration 0001's own DDL comment names
// as an example ('capture.classify', 0001:97).
type DecisionAction string

// ADR-0021 retired ActionCaptureDiscarded and put three members in its
// place. "capture.discarded" answered chitchat and out_of_scope with one
// row, which is the same collapse that answered a Spanish greeting with
// "Nothing to keep there.": the two kinds do different things now, so they
// leave different rows — capture.chitchat.answered and capture.out_of_scope
// — and capture.chat.failed records the outage that degrades the first one
// to silence, exactly as ActionCaptureDedupFailed beside it records a
// judge-provider outage. A vault written before this change still holds
// "capture.discarded" rows; nothing reads the vocabulary to interpret them,
// so they stay readable as the plain strings they always were.
//
// The fourteen capture/relation/correction members of the DecisionAction
// vocabulary — design D9, plus ActionCaptureDedupFailed (C14a: a
// judge-provider outage degrades the capture the same way
// ActionCaptureEmbeddingFailed already does for an embedding-provider
// outage, a decision D8 made and this one mirrors rather than re-argues)
// and, design D5, ActionCorrectionApplied/ActionCorrectionAmbiguous — the
// sanctioned R7.4 edit to this file for PR 12f-i's correction-audit slice.
// Order matches design D9's own declaration for its original eleven — the
// eight capture-time actions spec R4.5/R4.6/R4.7 and Q3a's refusal name,
// then the three relation-judging actions design D7 names — with the
// twelfth appended after its nearest sibling, ActionCaptureEmbeddingFailed,
// and the two correction actions appended last, rather than reordering what
// design D9 already fixed.
//
// The ten members below them are m2c's own — design §7.5, spec
// R4.2/R4.3/R5.8/R5.10 — one per consolidation phase's persistable effect
// kind (§7.5's own table), bringing the total to twenty-four. Unlike the
// fourteen above, every new segment is snake_case where it names a phase
// (expire_incomplete, pattern_eval — Phase.String()'s own spelling,
// internal/core/consolidation/phase.go — reused deliberately) or an effect
// kind coined here; design §7.5 states plainly that this does not match the
// fourteen's single-lowercase-word convention and is not claimed to.
const (
	ActionCaptureClassify           DecisionAction = "capture.classify"
	ActionCaptureUnparseable        DecisionAction = "capture.classify.unparseable"
	ActionCaptureUnclassifiable     DecisionAction = "capture.classify.unclassifiable"
	ActionCaptureConversed          DecisionAction = "capture.chitchat.answered"
	ActionCaptureOutOfScope         DecisionAction = "capture.out_of_scope"
	ActionCaptureUnitCreated        DecisionAction = "capture.unit.created"
	ActionCaptureEmbeddingFailed    DecisionAction = "capture.embedding.failed"
	ActionCaptureDedupFailed        DecisionAction = "capture.dedup.failed"
	ActionCaptureChatFailed         DecisionAction = "capture.chat.failed"
	ActionCapturePersonRefAmbiguous DecisionAction = "capture.person_ref.ambiguous"
	ActionCaptureArmedTimer         DecisionAction = "capture.armed.timer"
	ActionCaptureArmedTrigger       DecisionAction = "capture.armed.trigger"
	ActionCaptureArmedRecurring     DecisionAction = "capture.armed.recurring_trigger"
	ActionCaptureArmRefused         DecisionAction = "capture.arm.refused"
	// ActionCaptureTimerCancelled: a cancel from chat or from /ui/timers
	// moved a listed timer pending -> cancelled (ADR-0051); its context
	// names the surface.
	ActionCaptureTimerCancelled  DecisionAction = "capture.timer.cancelled"
	ActionCheckTriggerExpired    DecisionAction = "check.trigger.expired"
	ActionCheckTriggerLapsed     DecisionAction = "check.trigger.lapsed"
	ActionCheckReminderArmed     DecisionAction = "check.reminder.armed"
	ActionCheckReminderMoved     DecisionAction = "check.reminder.moved"
	ActionCheckReminderCancelled DecisionAction = "check.reminder.cancelled"
	ActionCheckReminderRefused   DecisionAction = "check.reminder.refused"
	ActionCheckTimerFired        DecisionAction = "check.timer.fired"
	ActionCheckTimerCancelled    DecisionAction = "check.timer.cancelled"
	ActionCheckConflictSkipped   DecisionAction = "check.conflict_skipped"
	ActionCheckTriggerFired      DecisionAction = "check.trigger.fired"
	ActionCheckTriggerDelivered  DecisionAction = "check.trigger.delivered"
	ActionCheckDeliveryFailed    DecisionAction = "check.delivery_failed"
	ActionCheckDigestSent        DecisionAction = "check.digest.sent"
	ActionCheckDigestHeld        DecisionAction = "check.digest.held"
	// ActionCheckCheckinReasked and ActionCheckCheckinExpired record the
	// morning digest asking an open check-in again and closing one nobody
	// answered (doc 02 §7). They are audit rows: the re-ask count lives on the
	// trigger, in payload.reasks, written by Reask with its restamp.
	ActionCheckCheckinReasked DecisionAction = "check.checkin.reasked"
	ActionCheckCheckinExpired DecisionAction = "check.checkin.expired"
	// ActionCheckCheckinReaskSkipped records a re-ask a morning could not
	// make because the check-in's unit could not be read (doc 02 §7).
	ActionCheckCheckinReaskSkipped DecisionAction = "check.checkin.reask_skipped"
	// ActionCheckFocusUnavailable records a digest sent without focus
	// adjacency because the keeper could not compute one. The digest is owed
	// to the user, so the failure is logged and not fatal (m4c design §3.5).
	ActionCheckFocusUnavailable    DecisionAction = "check.focus.unavailable"
	ActionCheckTimerRephraseFailed DecisionAction = "check.timer.rephrase_failed"
	ActionCaptureCheckInResolved   DecisionAction = "capture.checkin.resolved"
	ActionCaptureCheckInUnmatched  DecisionAction = "capture.checkin.unmatched"
	// ActionCaptureCheckInSnoozed records which open check-in a "not yet"
	// put off: the row the morning digest reads to ask it again (doc 02 §7).
	ActionCaptureCheckInSnoozed DecisionAction = "capture.checkin.snoozed"
	// ActionCaptureTaskClosed records a task a chat follow-up said was done,
	// archived with its armed reminders expired and its open check-ins
	// answered (doc 02 §5 step 4, ADR-0040); change-shaped, like the
	// reminder rows, so /ui/activity shows its status before and after.
	ActionCaptureTaskClosed DecisionAction = "capture.task.closed"
	// ActionCaptureEventClosed records an event a chat follow-up said already
	// happened, archived with its armed reminders expired and its open
	// check-ins answered (ADR-0046); the same change-shaped context as a
	// closed task's.
	ActionCaptureEventClosed        DecisionAction = "capture.event.closed"
	ActionCaptureDedupJudged        DecisionAction = "capture.dedup.judged"
	ActionRelationPersisted         DecisionAction = "relation.persisted"
	ActionRelationDiscarded         DecisionAction = "relation.discarded"
	ActionRelationDuplicateRecorded DecisionAction = "relation.duplicate.recorded"
	// ActionRelationTargetUnknown is capture's half of ADR-0026, and it is
	// deliberately not ActionRelationDiscarded. A discard is a judgment the
	// thresholds rejected — the model answered about a real candidate and
	// the answer was too weak. This one is a judgment about a unit the judge
	// was never shown, which no threshold can express. The Context carries
	// both halves, what was offered and what came back, because the pair is
	// the evidence. Connect's own is ActionConnectTargetUnknown.
	ActionRelationTargetUnknown DecisionAction = "relation.target_unknown"
	// ActionCorrectionApplied carries ADR-0016's pre-image: written before
	// the edit it describes, never after (design D5).
	ActionCorrectionApplied DecisionAction = "correction.applied"
	// ActionCorrectionAmbiguous records a decision with no vault effect —
	// the referent gate or the edit plan asked instead of picking (design
	// D2/D3, m1b D7's precedent for a discard that still explains itself).
	ActionCorrectionAmbiguous DecisionAction = "correction.ambiguous"
	// The three reminder rows a corrected event date writes (I29), each
	// before its trigger write and change-shaped (previous/next) so
	// /ui/activity shows it: an armed trigger moved to the new date, one
	// created because none was armed, and one expired because the new
	// date is past or another trigger carries it.
	ActionCorrectionReminderMoved     DecisionAction = "correction.reminder.moved"
	ActionCorrectionReminderArmed     DecisionAction = "correction.reminder.armed"
	ActionCorrectionReminderCancelled DecisionAction = "correction.reminder.cancelled"

	// ActionExpireIncompleteTransitioned covers expire_incomplete's one
	// effect kind — both ReasonIncompleteExpired and ReasonIncompletePromoted
	// travel in Decision.Context, not the Action (design §7.5).
	ActionExpireIncompleteTransitioned DecisionAction = "consolidate.expire_incomplete.transitioned"
	// ActionArchiveArchived is archive's transition itself.
	ActionArchiveArchived DecisionAction = "consolidate.archive.archived"
	// ActionArchiveConflictSkipped is spec R4.3's own separately-logged
	// effect: a race prevented a planned archive, which is a decision the
	// pass made, not a refusal (design §3.3(e)).
	ActionArchiveConflictSkipped DecisionAction = "consolidate.archive.conflict_skipped"
	// ActionStrengthenApplied is strengthen's one effect kind.
	ActionStrengthenApplied DecisionAction = "consolidate.strengthen.applied"
	// ActionConnectRelationPersisted is connect's one effect kind — no
	// second action for a discard, unlike capture's ActionRelationDiscarded
	// (design §7.1).
	ActionConnectRelationPersisted DecisionAction = "consolidate.connect.relation_persisted"
	// ActionConnectTargetUnknown is connect's half of ADR-0026. The comment
	// above says connect has no second action for a discard, and that still
	// holds: §7.1's divergence is about judgments the thresholds rejected.
	// This is not one. Connect renders exactly one candidate per judge call,
	// so any other ID is wrong by construction — which makes it the phase
	// where an unoffered target is least ambiguous and most worth seeing.
	ActionConnectTargetUnknown DecisionAction = "consolidate.connect.target_unknown"
	// ActionDeriveBeliefCreated and ActionDeriveBeliefReinforced are
	// derive's two distinguishable vault effects (R5.8's own create/
	// reinforce split).
	ActionDeriveBeliefCreated    DecisionAction = "consolidate.derive.belief_created"
	ActionDeriveBeliefReinforced DecisionAction = "consolidate.derive.belief_reinforced"
	// ActionDeriveBeliefSkipped is m4e's retired shield: a proposal was
	// not written because it hits a retired belief (by topic key or by
	// similarity), because the store refused the write after a
	// concurrent change (reason changed_since_read), or because its
	// vector was unusable while a retired belief exists, so the retired
	// check could not run (reason unusable_vector_retired_unchecked,
	// fail closed). One row per skip, one shared Context shape:
	// {topic_key, belief_id?, reason, similarity?, cause?,
	// proposed_content}.
	ActionDeriveBeliefSkipped DecisionAction = "consolidate.derive.belief_skipped"
	// ActionDeriveRetiredEmbedFailed is m4e's other derive row, with a
	// different Context shape ({belief_id, topic_key, cause}, m2c §7.5's
	// split rule): a retired belief's vector was unusable that night, so
	// it matched nothing semantically (it is still matched by key).
	ActionDeriveRetiredEmbedFailed DecisionAction = "consolidate.derive.retired_embed_failed"
	// ActionReweightBoostApplied is reweight's one effect kind — its
	// corrupted entries are never logged (design §3.3(e), spec R4.2's MUST
	// NOT).
	ActionReweightBoostApplied DecisionAction = "consolidate.reweight.boost_applied"
	// ActionPatternEvalStagnationFound and
	// ActionPatternEvalLoadHypothesisOpened are pattern_eval's two effect
	// kinds — R5.10 logs a stagnation finding and a firing load hypothesis
	// separately, since they carry different Context shapes.
	ActionPatternEvalStagnationFound      DecisionAction = "consolidate.pattern_eval.stagnation_found"
	ActionPatternEvalLoadHypothesisOpened DecisionAction = "consolidate.pattern_eval.load_hypothesis_opened"
	// ActionPatternEvalGoalCheckInArmed is the goal watcher's effect since M5
	// (doc 02 §7, ADR-0054): a stagnant goal due a check-in got one armed.
	// It replaces ActionPatternEvalStagnationFound, which only ever logged a
	// finding, every night; that action is kept for the rows already written.
	ActionPatternEvalGoalCheckInArmed DecisionAction = "consolidate.pattern_eval.goal_checkin_armed"
	// ActionCheckDigestGoalAsked is the morning digest asking a goal check-in
	// (doc 02 §7): fired and surfaced only once the digest was sent.
	ActionCheckDigestGoalAsked DecisionAction = "check.digest.goal_asked"
	// ActionLearnRelationThreshold is the learn slot's one effect kind (M5
	// link 2c): a relation type's thresholds moved one step, with the
	// evidence it was decided on.
	ActionLearnRelationThreshold DecisionAction = "consolidate.learn.relation_threshold"
	// ActionLearnGoalCadence is the learn slot's goal cadence change (M5
	// link 5): goal_stagnation_days moved one step, with its evidence.
	ActionLearnGoalCadence DecisionAction = "consolidate.learn.goal_cadence"
	// ActionLearningUndone and ActionLearningReleased are the summary's two
	// acts (ADR-0056): an undo restored a learned value's previous one and
	// pinned it; a release handed a pinned value back to the learner.
	ActionLearningUndone   DecisionAction = "learning.undone"
	ActionLearningReleased DecisionAction = "learning.released"

	// ActionConnectQuestionCreated is m3e's own addition (I09's storing
	// half): an Uncertain-band relation was stored and a pending_questions
	// row queued for it, in the same connect pass that persisted the
	// relation.
	ActionConnectQuestionCreated DecisionAction = "consolidate.connect.question_created"
	// ActionCheckDigestQuestionAsked records the digest surfacing one open
	// relation question (m3e, design §3.5).
	ActionCheckDigestQuestionAsked DecisionAction = "check.digest.question_asked"
	// ActionCheckQuestionExpired records a pending question closing as
	// resolution=expired after MaxDigestDeferrals digests with no answer
	// (m3e, design §3.5, spec R7) — a state transition, never a delete.
	ActionCheckQuestionExpired DecisionAction = "check.question.expired"
	// ActionCaptureRelationCheckInResolved and
	// ActionCaptureRelationCheckInUnmatched are m3e's own relation
	// check-in actions (design §3.7) — deliberately not
	// ActionCaptureCheckInResolved/Unmatched: a relation answer's Context
	// shape ({question_id, relation_id, resolution,
	// open_relation_questions}) differs from recordCheckIn's own
	// ({trigger_id, resolution, open_check_ins}), and m2c §7.5's rule
	// splits effects when their Context shapes differ.
	ActionCaptureRelationCheckInResolved  DecisionAction = "capture.relation_checkin.resolved"
	ActionCaptureRelationCheckInUnmatched DecisionAction = "capture.relation_checkin.unmatched"

	// ActionRelationConfirmed records a relation the user confirmed from
	// the graph (ADR-0050) or by a yes to Today's question (I09), written
	// after the raise with the confidence before and after, as
	// config.updated is.
	ActionRelationConfirmed DecisionAction = "relation.confirmed"
	// ActionRelationRejected is the pre-image row of a relation the user
	// deletes from the graph or by a no to Today's question, written before the delete (ADR-0016's order):
	// the whole row as it was, and next as nulls, because the delete leaves
	// nothing else that remembers it.
	ActionRelationRejected DecisionAction = "relation.rejected"

	// ActionBeliefEdited is m4e's pre-image row for a user's belief edit
	// (design §3.4, ADR-0016's order): written before the content changes,
	// with the previous and next values keyed by column name.
	ActionBeliefEdited DecisionAction = "belief.edited"
	// ActionBeliefRetired records a user's retirement of a belief
	// (active -> retired), written after the status write (design §3.4).
	ActionBeliefRetired DecisionAction = "belief.retired"
	// ActionConfigUpdated records a user's change of a vault setting,
	// written after the config write with the fields it changed and their
	// values in force before and after (ui-preferences design D4; the shape
	// m4e2-admin plans for its own settings).
	ActionConfigUpdated DecisionAction = "config.updated"
	// ActionConfigReminderMoved, ...Armed and ...Cancelled record what a
	// change of the reminder preferences did to an event's armed set
	// (ADR-0029 point 6): the correction.reminder.* rows' shape, for the
	// preferences' cause.
	ActionConfigReminderMoved     DecisionAction = "config.reminder.moved"
	ActionConfigReminderArmed     DecisionAction = "config.reminder.armed"
	ActionConfigReminderCancelled DecisionAction = "config.reminder.cancelled"
	// ActionConfigRemindersFollowed records that a change's re-arm reached
	// every event ahead; a config.updated row newer than the newest of these
	// is a re-arm still pending, which the next save finishes.
	ActionConfigRemindersFollowed DecisionAction = "config.reminders.followed"
)

// ActionCaptureVoiceTranscribed: the capture's text was a voice note's
// transcript (ADR-0062); its context names the outcome and the unit.
const ActionCaptureVoiceTranscribed DecisionAction = "capture.voice.transcribed"

// ActionCaptureTitleNamed and ActionCorrectionTitleNamed: Nooma wrote the title
// of a dated unit that had none, at capture and at correction (ADR-0065). Their
// context is change-shaped (unit_id, fields, previous null, next), so
// /ui/activity renders it with no template of its own.
const (
	ActionCaptureTitleNamed    DecisionAction = "capture.title.named"
	ActionCorrectionTitleNamed DecisionAction = "correction.title.named"
)

// ActionTitleNamed and ActionTitleUnnamed are the night's title phase (ADR-0065):
// named wrote a title where a dated unit had none (change-shaped context, like the
// capture and correction rows); unnamed records that the model was asked and the
// unit stays untitled (unit_id and reason), to be tried again the next night.
const (
	ActionTitleNamed   DecisionAction = "consolidate.title.named"
	ActionTitleUnnamed DecisionAction = "consolidate.title.unnamed"
)

// ActionCaptureTitleReminderRetexted, ActionCorrectionTitleReminderRetexted and
// ActionTitleReminderRetexted: Nooma, having just named a unit (the matching
// ...title.named row), rewrote the text an armed reminder of it says to the new
// title (fields: action_text only; it never changes when the reminder fires). It is
// the naming's own row on every path that names, never a correction's
// reminder.moved: the user corrected nothing. At capture the naming runs before any
// arming, so that row is the one that practically never appears.
const (
	ActionCaptureTitleReminderRetexted    DecisionAction = "capture.title.reminder_retexted"
	ActionCorrectionTitleReminderRetexted DecisionAction = "correction.title.reminder_retexted"
	ActionTitleReminderRetexted           DecisionAction = "consolidate.title.reminder_retexted"

	// The questions Nooma asks about a reminder, and the stop they serve
	// (design-repeating D13). The store writes none of them: the caller that
	// asks, answers or expires a question does, and the due scan writes
	// ActionCheckQuestionExpired when a window passes. ActionCaptureReminderUnbound
	// is a stop that found no reminder; ActionReminderStopped and
	// ActionReminderRestored are a stop and its undo.
	ActionCaptureQuestionAsked    DecisionAction = "capture.question.asked"
	ActionCaptureQuestionAnswered DecisionAction = "capture.question.answered"
	ActionCaptureQuestionExpired  DecisionAction = "capture.question.expired"
	ActionCaptureReminderUnbound  DecisionAction = "capture.reminder.unbound"
	ActionReminderStopped         DecisionAction = "reminder.stopped"
	ActionReminderRestored        DecisionAction = "reminder.restored"
)

// AllDecisionActions returns a fresh slice holding every DecisionAction
// vocabulary member (ninety-four; repocontract's list holds the count), in
// the order the constants above declare them. ActionCaptureVoiceTranscribed
// is ADR-0062's, listed after ActionCaptureTimerCancelled. The last six are
// the reminder questions' (D13). ActionCaptureTaskClosed is ADR-0040's, listed after
// ActionCaptureCheckInSnoozed, and ActionCaptureEventClosed ADR-0046's, after it. ActionCheckFocusUnavailable is m4c's, listed after
// ActionCheckDigestHeld. ActionDeriveBeliefSkipped and
// ActionDeriveRetiredEmbedFailed are m4e's, listed after
// ActionDeriveBeliefReinforced. The last five are m3e's own: ActionConnectQuestionCreated,
// ActionCheckDigestQuestionAsked, ActionCheckQuestionExpired,
// ActionCaptureRelationCheckInResolved and
// ActionCaptureRelationCheckInUnmatched. ActionBeliefEdited and
// ActionBeliefRetired are m4e's user-write rows, followed by
// ui-preferences' ActionConfigUpdated, its three config.reminder.* and
// ActionConfigRemindersFollowed.
//
// A function, not an exported var (design D1's reasoning, applied to this
// vocabulary too): an exported slice is mutable by any importer, and a
// mutated result could defeat a completeness check run from outside this
// package.
func AllDecisionActions() []DecisionAction {
	return []DecisionAction{
		ActionCaptureClassify, ActionCaptureUnparseable, ActionCaptureUnclassifiable,
		ActionCaptureConversed, ActionCaptureOutOfScope, ActionCaptureUnitCreated,
		ActionCaptureEmbeddingFailed, ActionCaptureDedupFailed, ActionCaptureChatFailed,
		ActionCapturePersonRefAmbiguous,
		ActionCaptureArmedTimer, ActionCaptureArmedTrigger, ActionCaptureArmedRecurring,
		ActionCaptureArmRefused, ActionCaptureTimerCancelled, ActionCaptureVoiceTranscribed,
		ActionCheckTriggerExpired, ActionCheckTriggerLapsed, ActionCheckReminderArmed, ActionCheckReminderMoved,
		ActionCheckReminderCancelled, ActionCheckReminderRefused, ActionCheckTimerFired, ActionCheckTimerCancelled,
		ActionCheckConflictSkipped, ActionCheckTriggerFired,
		ActionCheckTriggerDelivered, ActionCheckDeliveryFailed,
		ActionCheckDigestSent, ActionCheckDigestHeld, ActionCheckCheckinReasked, ActionCheckCheckinExpired, ActionCheckCheckinReaskSkipped,
		ActionCheckFocusUnavailable, ActionCheckTimerRephraseFailed,
		ActionCaptureCheckInResolved, ActionCaptureCheckInUnmatched, ActionCaptureCheckInSnoozed,
		ActionCaptureTaskClosed, ActionCaptureEventClosed,
		ActionCaptureDedupJudged,
		ActionRelationPersisted, ActionRelationDiscarded, ActionRelationDuplicateRecorded,
		ActionCorrectionApplied, ActionCorrectionAmbiguous,
		ActionCorrectionReminderMoved, ActionCorrectionReminderArmed, ActionCorrectionReminderCancelled,
		ActionExpireIncompleteTransitioned, ActionArchiveArchived, ActionArchiveConflictSkipped,
		ActionStrengthenApplied, ActionConnectRelationPersisted, ActionDeriveBeliefCreated,
		ActionDeriveBeliefReinforced, ActionDeriveBeliefSkipped, ActionDeriveRetiredEmbedFailed,
		ActionReweightBoostApplied, ActionPatternEvalStagnationFound,
		ActionPatternEvalLoadHypothesisOpened, ActionPatternEvalGoalCheckInArmed, ActionCheckDigestGoalAsked, ActionLearnRelationThreshold, ActionLearnGoalCadence, ActionLearningUndone, ActionLearningReleased,
		ActionConnectQuestionCreated, ActionCheckDigestQuestionAsked, ActionCheckQuestionExpired,
		ActionCaptureRelationCheckInResolved, ActionCaptureRelationCheckInUnmatched,
		ActionRelationConfirmed, ActionRelationRejected,
		ActionBeliefEdited, ActionBeliefRetired,
		ActionConfigUpdated, ActionConfigReminderMoved, ActionConfigReminderArmed, ActionConfigReminderCancelled,
		ActionConfigRemindersFollowed,
		ActionCaptureTitleNamed, ActionCorrectionTitleNamed,
		ActionTitleNamed, ActionTitleUnnamed,
		ActionCaptureTitleReminderRetexted, ActionCorrectionTitleReminderRetexted, ActionTitleReminderRetexted,
		ActionCaptureQuestionAsked, ActionCaptureQuestionAnswered, ActionCaptureQuestionExpired,
		ActionCaptureReminderUnbound, ActionReminderStopped, ActionReminderRestored,
	}
}

// Decision is one decision_log row (docs/03-data-model.md,
// migration 0001:95-102) — design D9.
type Decision struct {
	ID     string
	Action DecisionAction
	// Rationale is a human-readable sentence — doc 02 §11's own reasoning
	// requirement, not a code a caller has to look up.
	Rationale string
	// Context carries whatever structured detail the decision needs for
	// audit (spec R4.5) — doc 02 §11's glass box. Nil/empty is legal: the
	// column defaults to '{}' (migration 0001:98). How that default is
	// honored is internal/store/sqlite's concern, not this port's — the
	// fake enforces no column default at all, so that promise is proved at
	// L3, not here (internal/store/sqlite/decisionlog_integration_test.go).
	Context    json.RawMessage
	OccurredAt time.Time
}

// DecisionLog is the repository port over decision_log — design D9, spec
// R4.5. It is used exclusively from internal/brain: internal/core must not
// write to decision_log, directly or through a port (spec R4.5's own MUST
// NOT), and internal/ports is not on depguard's core-purity allow-list
// (.golangci.yml's core-purity rule lists only $gostd and
// internal/core itself), so internal/core cannot even import this file.
// That half of I12 is therefore free — lint-enforced, not tested (design
// D9's own note).
//
// No Delete*-prefixed method: decision_log is an audit trail, and CLAUDE.md
// non-negotiable #6 ("nothing is deleted in the vault") applies to it the
// same as it does to units. This is a convention this file follows, not one
// this PR mechanizes — I03's reflect check (design D5) is scoped to
// ports.UnitRepo alone.
type DecisionLog interface {
	// Record persists d. It returns ErrDecisionExists if a decision with
	// d.ID already exists — decision_log.id is a PRIMARY KEY (migration
	// 0001:96), and a caller-generated id colliding is a bug worth
	// surfacing rather than silently overwriting an existing row: an audit
	// trail that can be overwritten in place is not one.
	Record(ctx context.Context, d Decision) error

	// Since returns every decision recorded strictly after t —
	// occurred_at > t, never >=. That is what lets a caller pass the
	// occurred_at of the last decision it already read as the next call's
	// t without seeing that row a second time; an inclusive bound would
	// re-deliver it forever.
	//
	// Results are ordered by occurred_at ascending, tie-broken by id, so
	// two rows sharing one occurred_at value (the column carries no
	// uniqueness constraint) still come back in a deterministic order
	// across calls. limit bounds how many rows come back; when more than
	// limit rows qualify, the earliest limit are returned — the
	// read-forward-from-a-cursor shape this method exists for
	// (docs/02-cognitive-core.md §11: "Pull: everything is recorded and
	// explorable in the activity UI").
	Since(ctx context.Context, t time.Time, limit int) ([]Decision, error)

	// Before returns up to limit decisions strictly older than before,
	// ordered (occurred_at DESC, insertion sequence DESC); a nil before
	// starts at the newest. actionPrefix "" matches every row; otherwise
	// only rows whose action begins with it. limit < 1 returns an empty page
	// without reading.
	//
	// The tie-break is the row's insertion sequence, not its id: occurred_at
	// has one-second resolution and a consolidation pass stamps every effect
	// with one instant, while ids are random UUIDs, so an id tie-break would
	// show a pass in arbitrary order. Rows sharing an instant therefore come
	// back in reverse write order, and a cursor built from a returned row
	// (its OccurredAt and Seq) neither skips nor repeats a row, including
	// across a tie group larger than a page. Since is untouched: it stays
	// forward-only, ordered by id.
	Before(ctx context.Context, before *DecisionCursor, actionPrefix string, limit int) ([]DecisionRow, error)
}

// DecisionCursor is the position DecisionLog.Before reads strictly older
// than: a row's own OccurredAt and Seq.
type DecisionCursor struct {
	OccurredAt time.Time
	Seq        int64
}

// DecisionRow is a Decision together with its insertion sequence, so a
// reader can build the next DecisionCursor from a row it already holds.
// Seq is strictly increasing with write order within one DecisionLog.
type DecisionRow struct {
	Decision
	Seq int64
}

// ErrDecisionExists is returned by Record when a decision with the given
// ID already exists.
var ErrDecisionExists = errors.New("decision already exists")

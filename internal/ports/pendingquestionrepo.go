package ports

import (
	"context"
	"errors"
	"time"

	"github.com/rengo/nooma/internal/core/prospection"
)

// QuestionKind is what a pending question is about: a relation the nightly
// job is unsure of (m3e), or one of the three questions Nooma asks about a
// reminder (ADR-0031, ADR-0033).
type QuestionKind string

// The QuestionKind vocabulary, migration 0017's column comment order. The
// reminder kinds are core/prospection's strings, whose ReminderQuestionRules
// gives each its window.
const (
	QuestionKindRelation      QuestionKind = "relation"
	QuestionKindRemindWhen    QuestionKind = prospection.QuestionKindRemindWhen
	QuestionKindWhichReminder QuestionKind = prospection.QuestionKindWhichReminder
	QuestionKindUndo          QuestionKind = prospection.QuestionKindUndo
)

// AllQuestionKinds returns a fresh slice holding the QuestionKind vocabulary
// members, in the order the constants above declare them.
//
// A function, not an exported var (design D1's reasoning, the same rule
// AllDecisionActions and AllSignalTypes already follow): an exported slice
// is mutable by any importer, and a mutated result could defeat a
// completeness check run from outside this package.
func AllQuestionKinds() []QuestionKind {
	return []QuestionKind{QuestionKindRelation, QuestionKindRemindWhen, QuestionKindWhichReminder, QuestionKindUndo}
}

// QuestionResolution is how a pending question stopped being open.
//
// Deliberately not ports.TriggerResolution: engaged|declined|self_healed
// would record a relation confirmation as "engaged", an audit row that
// misdescribes what happened (doc 02 §11, and proposal §4's own argument
// against reusing triggers for this store).
type QuestionResolution string

// The QuestionResolution vocabulary, migration 0017's column comment order.
// confirmed and rejected are a relation's; answered and declined close a
// remind_when or which_reminder; restored closes an undo; expired is any kind's.
const (
	QuestionConfirmed QuestionResolution = "confirmed"
	QuestionRejected  QuestionResolution = "rejected"
	QuestionExpired   QuestionResolution = "expired"
	QuestionAnswered  QuestionResolution = "answered"
	QuestionDeclined  QuestionResolution = "declined"
	QuestionRestored  QuestionResolution = "restored"
)

// Valid reports whether r is a member of AllQuestionResolutions.
func (r QuestionResolution) Valid() bool {
	for _, v := range AllQuestionResolutions() {
		if v == r {
			return true
		}
	}
	return false
}

// AllQuestionResolutions returns a fresh slice holding the six
// QuestionResolution members — see AllQuestionKinds for why it is a
// function.
func AllQuestionResolutions() []QuestionResolution {
	return []QuestionResolution{
		QuestionConfirmed, QuestionRejected, QuestionExpired,
		QuestionAnswered, QuestionDeclined, QuestionRestored,
	}
}

// PendingQuestion is PendingQuestionRepo's WRITE shape. A question is
// always created queued and open: asked_at, resolved_at and resolution have
// no field here, so a row born already-answered is unrepresentable rather
// than merely refused.
type PendingQuestion struct {
	ID         string
	Kind       QuestionKind
	RelationID string
	CreatedAt  time.Time
}

// RelationQuestion is PendingQuestionRepo's READ shape: one pending_questions
// row joined to the relation it is about and to both of that relation's
// endpoints, in one read — ports.RelationRepo.Evidence's own stated reason
// applies unchanged (relationrepo.go:84-97): the alternative is relations,
// then units, then a zip in brain, which is two round trips and a
// correctness hazard if a row moves between them.
//
// Both Unasked and Open return it, though only the digest renders the two
// text contents today: the expiry sweep's own rationale names both
// endpoints too ("the question about X and Y expired unanswered"), so the
// join is load-bearing on both reads.
type RelationQuestion struct {
	ID           string
	RelationID   string
	RelationType string
	FromUnitID   string
	ToUnitID     string
	FromContent  string
	ToContent    string
	// Confidence is the relation's confidence as it stands, read in the same
	// join, so the digest can skip a dormant relation (I49) without a second
	// read per question.
	Confidence float64
	CreatedAt  time.Time
	// AskedAt is nil on every row Unasked returns, by construction — Unasked
	// only ever returns a queued (not-yet-asked) row.
	AskedAt *time.Time
}

// ReminderQuestion is the WRITE shape of a question about a reminder
// (design-repeating D10, D11): Ask creates it already asked and open.
type ReminderQuestion struct {
	ID   string
	Kind QuestionKind
	// UnitID is the unit the question is about; not a foreign key, a question
	// outlives its unit (ADR-0027).
	UnitID string
	// Options is the JSON the kind reads back, stored as given and never
	// interpreted: {"unit_ids": [...]} for a which_reminder, {"unit_id": ...,
	// "snapshot": ...} for an undo, empty for a remind_when.
	Options string
}

// AskedReminderQuestion is a ReminderQuestion as the reads return it, with the
// instant it was asked.
type AskedReminderQuestion struct {
	ReminderQuestion
	AskedAt time.Time
}

// PendingQuestionRepo is the repository port over pending_questions — design
// §3.2, ADR-0027, and (design-repeating D11) the questions about a reminder.
//
// The first seven methods are the relation questions' (m3e), with seven
// callers: Create (consolidate, when ProposeRelation's Band is Uncertain), Unasked (the digest's queue read), Open
// (disambiguation AND the digest's own expiry sweep), MarkAsked (the
// digest, after a successful send), Confirm/Reject (the check-in path),
// Expire (the digest's expiry sweep). No method with no caller, and no
// Delete-prefixed method — this port joins every other repository interface
// in test/conformance/i03_units_never_deleted_test.go's reflection sweep,
// with no carve-out: a pending question is a state machine, never a
// removal.
//
// Confirm, Reject and Expire take no resolution parameter: each is the one
// channel to its own literal. Resolve does take one and vets it against
// AllQuestionResolutions: the column has no CHECK (no table here does), so the
// port is the constraint.
type PendingQuestionRepo interface {
	// Create persists q. It returns ErrRelationNotFound when q.RelationID
	// names no relation — the referential check moves to INSERT time
	// instead of a foreign key (ADR-0027's own reasoning: the audit row
	// must outlive its subject, since RejectRelation deletes the relation a
	// question is about).
	Create(ctx context.Context, q PendingQuestion) error

	// Unasked returns every queued question (asked_at IS NULL, resolved_at
	// IS NULL) whose relation still exists, oldest created_at first, then
	// id — the digest's own FIFO queue (design §3.5's tie-break: ranking by
	// confidence would ask first about the relation closest to asserting
	// itself anyway).
	Unasked(ctx context.Context) ([]RelationQuestion, error)

	// Open returns every asked, unanswered question (asked_at IS NOT NULL,
	// resolved_at IS NULL) whose relation still exists, most recently asked
	// FIRST, then id — mirroring ports.TriggerRepo.Delivered's own order,
	// because disambiguation makes the identical "most recent" choice
	// resolveCheckIn does.
	Open(ctx context.Context) ([]RelationQuestion, error)

	// MarkAsked stamps asked_at. Precondition asked_at IS NULL, in the
	// UPDATE's WHERE clause and nowhere else — a question is asked exactly
	// once.
	MarkAsked(ctx context.Context, id string, at time.Time) error

	// Confirm sets resolved_at and resolution = confirmed in one statement,
	// under a resolved_at IS NULL precondition. It returns
	// ErrQuestionStatusConflict if the question is already closed, and
	// ErrQuestionNotFound if id does not exist.
	Confirm(ctx context.Context, id string, at time.Time) error

	// Reject sets resolved_at and resolution = rejected — Confirm's own
	// contract, for the rejected case.
	Reject(ctx context.Context, id string, at time.Time) error

	// Expire sets resolved_at and resolution = expired — Confirm's own
	// contract, for the digest's own expiry sweep (design §3.5, spec R7).
	Expire(ctx context.Context, id string, at time.Time) error

	// Ask creates a question about a reminder, already asked at `at`. At most
	// one non-undo reminder question is open at a time: Ask expires the
	// unresolved remind_when or which_reminder, whatever its window says, in the
	// same transaction, and returns it as it was asked so the caller writes the
	// expiry's decision row (D13). An undo has its own slot: asking one expires
	// nothing, and asking another kind never expires an undo.
	// ErrNotAReminderQuestion for a relation or unknown kind.
	Ask(ctx context.Context, q ReminderQuestion, at time.Time) (expired *AskedReminderQuestion, err error)

	// OpenReminderQuestion returns the open non-undo reminder question whose
	// window, judged from now, has not passed (its last instant is still
	// inside), or nil. A PURE READ (D11): a question past its window is hidden
	// and stays unresolved, so a dry run and Today can call it. Expiry is
	// Expire's, done by callers that may write.
	OpenReminderQuestion(ctx context.Context, now time.Time) (*AskedReminderQuestion, error)

	// OpenUndos returns the open undos still inside their window, most recently
	// asked first, then id. A pure read too.
	OpenUndos(ctx context.Context, now time.Time) ([]AskedReminderQuestion, error)

	// Resolve closes an open question, compare-and-set on resolved_at IS NULL
	// (S1): the caller that loses gets ErrQuestionClosed and does nothing.
	// ErrQuestionNotFound for an unknown id; ErrQuestionResolutionInvalid,
	// before any write, for a resolution outside AllQuestionResolutions.
	Resolve(ctx context.Context, id string, resolution QuestionResolution, at time.Time) error

	// LatestOpenAskedAt returns the newest asked_at among the unresolved
	// questions of every kind, relations included, or nil when none was asked.
	// It takes no clock and judges no window: a question past its window that
	// nobody has expired yet still counts.
	LatestOpenAskedAt(ctx context.Context) (*time.Time, error)
}

// Sentinel errors ports.PendingQuestionRepo implementations return.
var (
	// ErrQuestionNotFound is returned by Confirm, Reject and Expire when no
	// pending question with the given id exists.
	ErrQuestionNotFound = errors.New("pending question not found")

	// ErrQuestionStatusConflict is returned by Confirm, Reject and Expire
	// when the question's resolved_at is already set.
	ErrQuestionStatusConflict = errors.New("pending question is no longer in the expected status")

	// ErrQuestionClosed is ErrQuestionStatusConflict under the name D11 gives
	// it: Resolve's answer when another path closed the question first.
	ErrQuestionClosed = ErrQuestionStatusConflict

	// ErrNotAReminderQuestion is Ask's answer to any other kind.
	ErrNotAReminderQuestion = errors.New("not a reminder question kind")

	// ErrQuestionResolutionInvalid is Resolve's answer to a non-member.
	ErrQuestionResolutionInvalid = errors.New("not a question resolution")
)

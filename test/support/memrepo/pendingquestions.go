package memrepo

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/ports"
)

// relationStub is what PendingQuestions.EnsureRelation records about a
// relation id — enough to answer RelationQuestion's own join (design §3.2)
// without this fake duplicating memrepo.Relations's own storage.
type relationStub struct {
	relType     string
	fromUnitID  string
	toUnitID    string
	fromContent string
	toContent   string
	confidence  float64
}

// storedQuestion is one pending_questions row plus the bookkeeping
// PendingQuestion's write shape deliberately excludes — askedAt, resolvedAt
// and resolution are all written by a later transition, never by Create.
type storedQuestion struct {
	q ports.PendingQuestion
	// reminder is the unit and options of a reminder question, whose q holds
	// only its id, kind and the instant it was asked.
	reminder   ports.ReminderQuestion
	askedAt    *time.Time
	resolvedAt *time.Time
	resolution ports.QuestionResolution
}

// PendingQuestions is an in-memory ports.PendingQuestionRepo. The zero value
// is not usable — call NewPendingQuestions. Two instances share no state,
// matching memrepo.Relations's own isolation rule.
type PendingQuestions struct {
	mu        sync.Mutex
	questions map[string]storedQuestion
	relations map[string]relationStub
}

var _ ports.PendingQuestionRepo = (*PendingQuestions)(nil)

// NewPendingQuestions returns an empty, ready-to-use in-memory
// ports.PendingQuestionRepo.
func NewPendingQuestions() *PendingQuestions {
	return &PendingQuestions{
		questions: make(map[string]storedQuestion),
		relations: make(map[string]relationStub),
	}
}

// EnsureRelation implements repocontract.PendingQuestionHarness. It records
// enough about relationID for Create's existence check and for the joined
// RelationQuestion reads to answer — the fake's own equivalent of a real
// relations+units join.
func (r *PendingQuestions) EnsureRelation(_ *testing.T, relationID, relType, fromUnitID, toUnitID, fromContent, toContent string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.relations[relationID] = relationStub{
		relType: relType, fromUnitID: fromUnitID, toUnitID: toUnitID,
		fromContent: fromContent, toContent: toContent, confidence: 0.4,
	}
}

// SetRelationConfidence implements repocontract.PendingQuestionHarness: the
// confidence the joined reads report, 0.4 as EnsureRelation seeds it, as the
// store's own harness does.
func (r *PendingQuestions) SetRelationConfidence(_ *testing.T, relationID string, confidence float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stub := r.relations[relationID]
	stub.confidence = confidence
	r.relations[relationID] = stub
}

// ForgetRelation implements repocontract.PendingQuestionHarness. It removes
// relationID from the fake's own relation-existence set, so Unasked/Open's
// inner-join behaviour (R8's mitigation: a question whose relation is gone
// is skipped, not failed on) can be exercised without a real DELETE.
func (r *PendingQuestions) ForgetRelation(_ *testing.T, relationID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.relations, relationID)
}

// Create implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Create(_ context.Context, q ports.PendingQuestion) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.relations[q.RelationID]; !ok {
		return ports.ErrRelationNotFound
	}
	r.questions[q.ID] = storedQuestion{q: q}
	return nil
}

// Unasked implements ports.PendingQuestionRepo. Queued rows (asked_at and
// resolved_at both nil) whose relation still exists, oldest created_at
// first, then id.
func (r *PendingQuestions) Unasked(_ context.Context) ([]ports.RelationQuestion, error) {
	return r.filtered(func(s storedQuestion) bool {
		return s.askedAt == nil && s.resolvedAt == nil
	}, func(a, b ports.RelationQuestion) bool {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	}), nil
}

// Open implements ports.PendingQuestionRepo. Asked, unanswered rows whose
// relation still exists, most recently asked FIRST, then id.
func (r *PendingQuestions) Open(_ context.Context) ([]ports.RelationQuestion, error) {
	return r.filtered(func(s storedQuestion) bool {
		return s.askedAt != nil && s.resolvedAt == nil
	}, func(a, b ports.RelationQuestion) bool {
		if !a.AskedAt.Equal(*b.AskedAt) {
			return a.AskedAt.After(*b.AskedAt)
		}
		return a.ID > b.ID
	}), nil
}

// filtered is the shared read behind Unasked and Open: every stored
// question matching keep, whose relation still exists (the inner-join
// design §3.2 requires), rendered into RelationQuestion and sorted by less.
func (r *PendingQuestions) filtered(keep func(storedQuestion) bool, less func(a, b ports.RelationQuestion) bool) []ports.RelationQuestion {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]ports.RelationQuestion, 0, len(r.questions))
	for _, s := range r.questions {
		// A reminder question has no relation: it is not the digest's.
		if s.q.Kind != ports.QuestionKindRelation || !keep(s) {
			continue
		}
		rel, ok := r.relations[s.q.RelationID]
		if !ok {
			// R8's mitigation: a question whose relation is gone is
			// skipped, not failed on.
			continue
		}
		rq := ports.RelationQuestion{
			ID: s.q.ID, RelationID: s.q.RelationID, RelationType: rel.relType,
			FromUnitID: rel.fromUnitID, ToUnitID: rel.toUnitID,
			FromContent: rel.fromContent, ToContent: rel.toContent, Confidence: rel.confidence,
			CreatedAt: s.q.CreatedAt,
		}
		if s.askedAt != nil {
			when := *s.askedAt
			rq.AskedAt = &when
		}
		out = append(out, rq)
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out
}

// MarkAsked implements ports.PendingQuestionRepo. Precondition asked_at IS
// NULL — a question is asked exactly once.
func (r *PendingQuestions) MarkAsked(_ context.Context, id string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.questions[id]
	if !ok {
		return ports.ErrQuestionNotFound
	}
	if s.askedAt != nil {
		return ports.ErrQuestionStatusConflict
	}
	when := at
	s.askedAt = &when
	r.questions[id] = s
	return nil
}

// Confirm implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Confirm(ctx context.Context, id string, at time.Time) error {
	return r.resolve(id, at, ports.QuestionConfirmed)
}

// Reject implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Reject(ctx context.Context, id string, at time.Time) error {
	return r.resolve(id, at, ports.QuestionRejected)
}

// Expire implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Expire(ctx context.Context, id string, at time.Time) error {
	return r.resolve(id, at, ports.QuestionExpired)
}

// Ask implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Ask(_ context.Context, q ports.ReminderQuestion, at time.Time) (*ports.AskedReminderQuestion, error) {
	if _, ok := prospection.ReminderQuestionRules(string(q.Kind)); !ok {
		return nil, ports.ErrNotAReminderQuestion
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	var replaced *ports.AskedReminderQuestion
	if q.Kind != ports.QuestionKindUndo {
		for id, s := range r.questions {
			if s.resolvedAt != nil || s.q.Kind == ports.QuestionKindRelation || s.q.Kind == ports.QuestionKindUndo {
				continue
			}
			asked := r.asked(s)
			if replaced == nil || asked.AskedAt.After(replaced.AskedAt) {
				replaced = &asked
			}
			when := at
			s.resolvedAt, s.resolution = &when, ports.QuestionExpired
			r.questions[id] = s
		}
	}
	when := at
	r.questions[q.ID] = storedQuestion{
		q:        ports.PendingQuestion{ID: q.ID, Kind: q.Kind, CreatedAt: at},
		reminder: q, askedAt: &when,
	}
	return replaced, nil
}

// asked renders a stored reminder question as the reads return it.
func (r *PendingQuestions) asked(s storedQuestion) ports.AskedReminderQuestion {
	return ports.AskedReminderQuestion{ReminderQuestion: s.reminder, AskedAt: *s.askedAt}
}

// openWithin returns the unresolved reminder questions of the kinds keep
// accepts whose window, judged from now, has not passed, most recently asked
// first, then id.
func (r *PendingQuestions) openWithin(now time.Time, keep func(ports.QuestionKind) bool) []ports.AskedReminderQuestion {
	r.mu.Lock()
	defer r.mu.Unlock()

	var out []ports.AskedReminderQuestion
	for _, s := range r.questions {
		rules, ok := prospection.ReminderQuestionRules(string(s.q.Kind))
		if !ok || s.resolvedAt != nil || !keep(s.q.Kind) {
			continue
		}
		if now.After(s.askedAt.Add(rules.Window)) {
			continue
		}
		out = append(out, r.asked(s))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].AskedAt.Equal(out[j].AskedAt) {
			return out[i].AskedAt.After(out[j].AskedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// OpenReminderQuestion implements ports.PendingQuestionRepo: a pure read.
func (r *PendingQuestions) OpenReminderQuestion(_ context.Context, now time.Time) (*ports.AskedReminderQuestion, error) {
	open := r.openWithin(now, func(k ports.QuestionKind) bool { return k != ports.QuestionKindUndo })
	if len(open) == 0 {
		return nil, nil
	}
	return &open[0], nil
}

// OpenUndos implements ports.PendingQuestionRepo: a pure read.
func (r *PendingQuestions) OpenUndos(_ context.Context, now time.Time) ([]ports.AskedReminderQuestion, error) {
	return r.openWithin(now, func(k ports.QuestionKind) bool { return k == ports.QuestionKindUndo }), nil
}

// Resolve implements ports.PendingQuestionRepo.
func (r *PendingQuestions) Resolve(_ context.Context, id string, resolution ports.QuestionResolution, at time.Time) error {
	valid := false
	for _, v := range ports.AllQuestionResolutions() {
		valid = valid || v == resolution
	}
	if !valid {
		return ports.ErrQuestionResolutionInvalid
	}
	return r.resolve(id, at, resolution)
}

// LatestOpenAskedAt implements ports.PendingQuestionRepo.
func (r *PendingQuestions) LatestOpenAskedAt(_ context.Context) (*time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var latest *time.Time
	for _, s := range r.questions {
		if s.resolvedAt != nil || s.askedAt == nil {
			continue
		}
		if latest == nil || s.askedAt.After(*latest) {
			when := *s.askedAt
			latest = &when
		}
	}
	return latest, nil
}

// resolve is Confirm/Reject/Expire's shared precondition: resolved_at IS
// NULL, set together with its own resolution literal.
func (r *PendingQuestions) resolve(id string, at time.Time, resolution ports.QuestionResolution) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	s, ok := r.questions[id]
	if !ok {
		return ports.ErrQuestionNotFound
	}
	if s.resolvedAt != nil {
		return ports.ErrQuestionStatusConflict
	}
	when := at
	s.resolvedAt = &when
	s.resolution = resolution
	r.questions[id] = s
	return nil
}

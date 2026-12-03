package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/ports"
)

// PendingQuestionRepo is the SQLite-backed ports.PendingQuestionRepo over
// pending_questions (migration 0004) — design D6's "answered twice"
// standing rule: the same repocontract.RunPendingQuestionRepo suite that
// runs against test/support/memrepo's fake at L2 runs against this type at
// L3, over a real migrated vault.
type PendingQuestionRepo struct {
	db *sql.DB
}

// NewPendingQuestionRepo returns a ports.PendingQuestionRepo backed by v's
// already-migrated vault.
func NewPendingQuestionRepo(v *Vault) *PendingQuestionRepo {
	return &PendingQuestionRepo{db: v.db}
}

var _ ports.PendingQuestionRepo = (*PendingQuestionRepo)(nil)

// Create implements ports.PendingQuestionRepo. INSERT ... SELECT ... WHERE
// EXISTS is the referential check ADR-0027 chose over a foreign key: it
// costs nothing at read time and, unlike a constraint, places no obligation
// on a later DELETE FROM relations (the FK was refused precisely so a
// rejection's delete cannot cascade into the question row that records
// it).
func (r *PendingQuestionRepo) Create(ctx context.Context, q ports.PendingQuestion) error {
	const query = `
INSERT INTO pending_questions (id, kind, relation_id, created_at)
SELECT ?, ?, ?, ?
WHERE EXISTS (SELECT 1 FROM relations WHERE id = ?)`

	res, err := r.db.ExecContext(ctx, query,
		q.ID, string(q.Kind), q.RelationID, formatUnitTime(q.CreatedAt), q.RelationID)
	if err != nil {
		return fmt.Errorf("inserting pending question %q: %w", q.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("pending question %q: rows affected: %w", q.ID, err)
	}
	if n == 0 {
		return ports.ErrRelationNotFound
	}
	return nil
}

// Unasked implements ports.PendingQuestionRepo — the digest's own queue:
// oldest created_at first, then id, matching idx_pending_questions_unasked.
func (r *PendingQuestionRepo) Unasked(ctx context.Context) ([]ports.RelationQuestion, error) {
	return r.relationQuestions(ctx,
		`pq.kind = 'relation' AND pq.asked_at IS NULL AND pq.resolved_at IS NULL`, `pq.created_at, pq.id`)
}

// Open implements ports.PendingQuestionRepo — the disambiguation pool and
// the expiry sweep: most recently asked first, then id, mirroring
// ports.TriggerRepo.Delivered's own order.
func (r *PendingQuestionRepo) Open(ctx context.Context) ([]ports.RelationQuestion, error) {
	return r.relationQuestions(ctx,
		`pq.kind = 'relation' AND pq.asked_at IS NOT NULL AND pq.resolved_at IS NULL`, `pq.asked_at DESC, pq.id DESC`)
}

// relationQuestions is the shared read behind Unasked and Open: one query
// joining pending_questions to relations and both endpoints' units, so a
// question whose relation was deleted is skipped rather than surfaced or
// failed on (R8's mitigation) — never relations, then units, then a zip in
// Go (RelationRepo.Evidence's own stated reason, design §3.2).
func (r *PendingQuestionRepo) relationQuestions(ctx context.Context, where, order string) ([]ports.RelationQuestion, error) {
	query := `
SELECT pq.id, pq.relation_id, r.type, r.from_unit_id, r.to_unit_id, uf.content, ut.content, r.confidence, pq.created_at, pq.asked_at
FROM pending_questions pq
JOIN relations r ON r.id = pq.relation_id
JOIN units uf ON uf.id = r.from_unit_id
JOIN units ut ON ut.id = r.to_unit_id
WHERE ` + where + `
ORDER BY ` + order

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("reading pending questions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ports.RelationQuestion, 0)
	for rows.Next() {
		var (
			rq          ports.RelationQuestion
			createdAtTx string
			askedAtTx   sql.NullString
		)
		if err := rows.Scan(&rq.ID, &rq.RelationID, &rq.RelationType, &rq.FromUnitID, &rq.ToUnitID,
			&rq.FromContent, &rq.ToContent, &rq.Confidence, &createdAtTx, &askedAtTx); err != nil {
			return nil, fmt.Errorf("scanning a pending question row: %w", err)
		}
		at, err := time.Parse(unitTimeLayout, createdAtTx)
		if err != nil {
			return nil, fmt.Errorf("pending question %q: created_at: %w", rq.ID, err)
		}
		rq.CreatedAt = at
		if askedAtTx.Valid {
			asked, err := time.Parse(unitTimeLayout, askedAtTx.String)
			if err != nil {
				return nil, fmt.Errorf("pending question %q: asked_at: %w", rq.ID, err)
			}
			rq.AskedAt = &asked
		}
		out = append(out, rq)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading pending questions: %w", err)
	}
	return out, nil
}

// MarkAsked implements ports.PendingQuestionRepo. One UPDATE under an
// asked_at IS NULL precondition — a question is asked exactly once.
func (r *PendingQuestionRepo) MarkAsked(ctx context.Context, id string, at time.Time) error {
	return r.transition(ctx, id,
		`UPDATE pending_questions SET asked_at = ? WHERE id = ? AND asked_at IS NULL`,
		formatUnitTime(at), id)
}

// Confirm implements ports.PendingQuestionRepo.
func (r *PendingQuestionRepo) Confirm(ctx context.Context, id string, at time.Time) error {
	return r.resolve(ctx, id, at, ports.QuestionConfirmed)
}

// Reject implements ports.PendingQuestionRepo.
func (r *PendingQuestionRepo) Reject(ctx context.Context, id string, at time.Time) error {
	return r.resolve(ctx, id, at, ports.QuestionRejected)
}

// Expire implements ports.PendingQuestionRepo.
func (r *PendingQuestionRepo) Expire(ctx context.Context, id string, at time.Time) error {
	return r.resolve(ctx, id, at, ports.QuestionExpired)
}

// resolve is Confirm/Reject/Expire's shared statement: resolved_at and
// resolution are set together, in ONE statement, under a resolved_at IS
// NULL precondition — no method above takes a resolution parameter, so the
// literal lives in one of exactly three call sites inside this file and
// never crosses the port.
func (r *PendingQuestionRepo) resolve(ctx context.Context, id string, at time.Time, resolution ports.QuestionResolution) error {
	return r.transition(ctx, id,
		`UPDATE pending_questions SET resolved_at = ?, resolution = ? WHERE id = ? AND resolved_at IS NULL`,
		formatUnitTime(at), string(resolution), id)
}

// transition distinguishes "no such question" from "the precondition did
// not hold" — the two-statement shape ports.TriggerRepo's own
// implementation uses (triggerrepo.go's guardedUpdate), for the identical
// reason: the UPDATE's own WHERE is what decides a race, and the SELECT
// exists only to make the not-found case honest.
func (r *PendingQuestionRepo) transition(ctx context.Context, id, query string, args ...any) error {
	var exists int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM pending_questions WHERE id = ?`, id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ports.ErrQuestionNotFound
	}
	if err != nil {
		return fmt.Errorf("reading pending question %q: %w", id, err)
	}

	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("updating pending question %q: %w", id, err)
	}
	return requireRowAffected(res, ports.ErrQuestionStatusConflict)
}

// Ask implements ports.PendingQuestionRepo. Expiring the one it replaces and
// inserting the new one are one transaction (design-repeating D11).
func (r *PendingQuestionRepo) Ask(ctx context.Context, q ports.ReminderQuestion, at time.Time) (*ports.AskedReminderQuestion, error) {
	if _, ok := prospection.ReminderQuestionRules(string(q.Kind)); !ok {
		return nil, ports.ErrNotAReminderQuestion
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("asking question %q: begin: %w", q.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var replaced []ports.AskedReminderQuestion
	if q.Kind != ports.QuestionKindUndo {
		replaced, err = scanAskedReminderQuestions(ctx, tx,
			`kind IN ('remind_when', 'which_reminder') AND resolved_at IS NULL`)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE pending_questions SET resolved_at = ?, resolution = ?
			 WHERE kind IN ('remind_when', 'which_reminder') AND resolved_at IS NULL`,
			formatUnitTime(at), string(ports.QuestionExpired)); err != nil {
			return nil, fmt.Errorf("asking question %q: expiring the open one: %w", q.ID, err)
		}
	}
	when := formatUnitTime(at)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pending_questions (id, kind, unit_id, options, created_at, asked_at) VALUES (?, ?, ?, ?, ?, ?)`,
		q.ID, string(q.Kind), textToNull(q.UnitID), textToNull(q.Options), when, when); err != nil {
		return nil, fmt.Errorf("asking question %q: insert: %w", q.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("asking question %q: commit: %w", q.ID, err)
	}
	if len(replaced) == 0 {
		return nil, nil
	}
	return &replaced[0], nil
}

// OpenReminderQuestion implements ports.PendingQuestionRepo: a pure read. The
// window is a function of the kind, so the rows are judged in Go.
func (r *PendingQuestionRepo) OpenReminderQuestion(ctx context.Context, now time.Time) (*ports.AskedReminderQuestion, error) {
	open, err := r.openWithin(ctx, now, `kind IN ('remind_when', 'which_reminder')`)
	if err != nil || len(open) == 0 {
		return nil, err
	}
	return &open[0], nil
}

// OpenUndos implements ports.PendingQuestionRepo.
func (r *PendingQuestionRepo) OpenUndos(ctx context.Context, now time.Time) ([]ports.AskedReminderQuestion, error) {
	return r.openWithin(ctx, now, `kind = 'undo'`)
}

// openWithin keeps the unresolved questions where selects whose kind's window,
// judged from now, has not passed (its last instant is still inside).
func (r *PendingQuestionRepo) openWithin(ctx context.Context, now time.Time, where string) ([]ports.AskedReminderQuestion, error) {
	all, err := scanAskedReminderQuestions(ctx, r.db, where+` AND resolved_at IS NULL`)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, q := range all {
		rules, _ := prospection.ReminderQuestionRules(string(q.Kind))
		if !now.After(q.AskedAt.Add(rules.Window)) {
			out = append(out, q)
		}
	}
	return out, nil
}

// queryer is what a read needs: a *sql.DB or the *sql.Tx Ask holds.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// scanAskedReminderQuestions reads the asked reminder questions where selects,
// most recently asked first, then id.
func scanAskedReminderQuestions(ctx context.Context, q queryer, where string) ([]ports.AskedReminderQuestion, error) {
	rows, err := q.QueryContext(ctx, `
SELECT id, kind, COALESCE(unit_id, ''), COALESCE(options, ''), asked_at
FROM pending_questions
WHERE asked_at IS NOT NULL AND `+where+`
ORDER BY asked_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("reading reminder questions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []ports.AskedReminderQuestion
	for rows.Next() {
		var (
			a        ports.AskedReminderQuestion
			kind, at string
		)
		if err := rows.Scan(&a.ID, &kind, &a.UnitID, &a.Options, &at); err != nil {
			return nil, fmt.Errorf("scanning a reminder question: %w", err)
		}
		a.Kind = ports.QuestionKind(kind)
		if a.AskedAt, err = time.Parse(unitTimeLayout, at); err != nil {
			return nil, fmt.Errorf("reminder question %q: asked_at: %w", a.ID, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading reminder questions: %w", err)
	}
	return out, nil
}

// Resolve implements ports.PendingQuestionRepo, vetting the resolution because
// the column has no CHECK.
func (r *PendingQuestionRepo) Resolve(ctx context.Context, id string, resolution ports.QuestionResolution, at time.Time) error {
	if !resolution.Valid() {
		return ports.ErrQuestionResolutionInvalid
	}
	return r.resolve(ctx, id, at, resolution)
}

// LatestOpenAskedAt implements ports.PendingQuestionRepo.
func (r *PendingQuestionRepo) LatestOpenAskedAt(ctx context.Context) (*time.Time, error) {
	var at sql.NullString
	if err := r.db.QueryRowContext(ctx,
		`SELECT MAX(asked_at) FROM pending_questions WHERE asked_at IS NOT NULL AND resolved_at IS NULL`).Scan(&at); err != nil {
		return nil, fmt.Errorf("reading the latest open question: %w", err)
	}
	if !at.Valid {
		return nil, nil
	}
	t, err := time.Parse(unitTimeLayout, at.String)
	if err != nil {
		return nil, fmt.Errorf("latest open question: asked_at: %w", err)
	}
	return &t, nil
}

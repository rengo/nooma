//go:build integration

package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

const widenMigration = "0017_reminder_questions.sql"

type questionRow struct {
	id, kind, relationID, createdAt string
	askedAt, resolvedAt, resolution sql.NullString
	unitID, options                 sql.NullString
}

func readQuestionRows(t *testing.T, db *sql.DB) map[string]questionRow {
	t.Helper()
	rows, err := db.Query(`SELECT id, kind, COALESCE(relation_id, '<null>'), created_at, asked_at, resolved_at, resolution, unit_id, options FROM pending_questions`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]questionRow{}
	for rows.Next() {
		var r questionRow
		if err := rows.Scan(&r.id, &r.kind, &r.relationID, &r.createdAt, &r.askedAt, &r.resolvedAt, &r.resolution, &r.unitID, &r.options); err != nil {
			t.Fatal(err)
		}
		out[r.id] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestM2_RebuildKeepsEveryRelationQuestionAndIndex: a vault that holds
// relation questions in every state when 0017 runs keeps each one, field for
// field, and both partial indexes come back as they were. The table is
// rebuilt (relation_id becomes nullable, unit_id and options are added), so
// this is the migration that could lose published data. Nothing is deleted.
func TestM2_RebuildKeepsEveryRelationQuestionAndIndex(t *testing.T) {
	type seed struct{ id, relation, created, asked, resolved, resolution string }
	seeds := []seed{
		{"q-queued", "rel-1", "2026-10-01T08:00:00Z", "", "", ""},
		{"q-asked", "rel-2", "2026-10-02T08:00:00Z", "2026-10-03T07:00:00Z", "", ""},
		{"q-confirmed", "rel-3", "2026-10-02T09:00:00Z", "2026-10-03T07:00:00Z", "2026-10-03T08:00:00Z", "confirmed"},
		{"q-rejected", "rel-4", "2026-10-02T10:00:00Z", "2026-10-03T07:00:00Z", "2026-10-03T08:30:00Z", "rejected"},
		{"q-expired", "rel-5", "2026-10-02T11:00:00Z", "2026-10-03T07:00:00Z", "2026-10-09T07:00:00Z", "expired"},
	}
	nullable := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	db := backfilledBefore(t, widenMigration, func(exec func(string, ...any)) {
		for _, s := range seeds {
			exec(`INSERT INTO pending_questions (id, kind, relation_id, created_at, asked_at, resolved_at, resolution)
			      VALUES (?, 'relation', ?, ?, ?, ?, ?)`,
				s.id, s.relation, s.created, nullable(s.asked), nullable(s.resolved), nullable(s.resolution))
		}
	})

	got := readQuestionRows(t, db)
	if len(got) != len(seeds) {
		t.Fatalf("%d questions after 0017, want the %d it started with: %+v", len(got), len(seeds), got)
	}
	for _, s := range seeds {
		r, ok := got[s.id]
		if !ok {
			t.Errorf("question %s is gone after 0017", s.id)
			continue
		}
		if r.kind != "relation" || r.relationID != s.relation || r.createdAt != s.created ||
			r.askedAt.String != s.asked || r.askedAt.Valid != (s.asked != "") ||
			r.resolvedAt.String != s.resolved || r.resolvedAt.Valid != (s.resolved != "") ||
			r.resolution.String != s.resolution || r.resolution.Valid != (s.resolution != "") {
			t.Errorf("question %s after 0017 = %+v, want %+v", s.id, r, s)
		}
		if r.unitID.Valid || r.options.Valid {
			t.Errorf("question %s gained a unit or options it never had: %+v", s.id, r)
		}
	}

	// Both indexes exist, partial, on the same column, with the same predicate.
	wantIndexes := map[string]struct{ column, where string }{
		"idx_pending_questions_unasked": {"created_at", "asked_at is null and resolved_at is null"},
		"idx_pending_questions_open":    {"asked_at", "asked_at is not null and resolved_at is null"},
	}
	for name, want := range wantIndexes {
		var ddl string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ? AND tbl_name = 'pending_questions'`, name).Scan(&ddl); err != nil {
			t.Errorf("index %s is missing after 0017: %v", name, err)
			continue
		}
		flat := strings.ToLower(strings.Join(strings.Fields(ddl), " "))
		if !strings.Contains(flat, "("+want.column+")") || !strings.Contains(flat, "where "+want.where) {
			t.Errorf("index %s = %q, want a partial index on %s where %s", name, ddl, want.column, want.where)
		}
	}

	// The widened shape: a reminder question has no relation.
	if _, err := db.Exec(`INSERT INTO pending_questions (id, kind, unit_id, options, created_at, asked_at)
	                      VALUES ('q-new', 'remind_when', 'u-1', '{"unit_ids":["u-1"]}', '2026-10-10T08:00:00Z', '2026-10-10T08:00:00Z')`); err != nil {
		t.Errorf("a reminder question with no relation cannot be stored after 0017: %v", err)
	}
}

// TestRelationReadsIgnoreAReminderRowThatNamesARelation: the relation reads
// choose their rows by kind, not only by the join. No write path gives a
// reminder question a relation_id, but the column is there, and a row that did
// carry one must still never reach the digest as a relation question.
func TestRelationReadsIgnoreAReminderRowThatNamesARelation(t *testing.T) {
	v := openTestVault(t)
	h := pendingQuestionHarness{PendingQuestionRepo: NewPendingQuestionRepo(v), v: v}
	h.EnsureRelation(t, "rel-1", "same_topic", "unit-a", "unit-b", "a", "b")
	for _, q := range []struct{ id, kind, asked string }{
		{"q-queued", "remind_when", ""},
		{"q-open", "which_reminder", "2026-09-01T08:00:00Z"},
	} {
		var asked any
		if q.asked != "" {
			asked = q.asked
		}
		if _, err := v.db.Exec(`INSERT INTO pending_questions (id, kind, relation_id, created_at, asked_at)
		                        VALUES (?, ?, 'rel-1', '2026-09-01T08:00:00Z', ?)`, q.id, q.kind, asked); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if got, err := h.Unasked(ctx); err != nil || len(got) != 0 {
		t.Errorf("Unasked = %+v, %v; a reminder row is not a relation question", got, err)
	}
	if got, err := h.Open(ctx); err != nil || len(got) != 0 {
		t.Errorf("Open = %+v, %v; a reminder row is not a relation question", got, err)
	}
}

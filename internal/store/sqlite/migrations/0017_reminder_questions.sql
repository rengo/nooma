-- pending_questions learns remind_when, which_reminder and undo (ADR-0031,
-- ADR-0033): questions about a unit, not a relation, so relation_id stops being
-- NOT NULL. SQLite cannot drop that in place, so the table is rebuilt: rows
-- copied, old table dropped, copy renamed, both partial indexes recreated.
-- Nothing is lost. unit_id has no foreign key (ADR-0027's reasons). The table
-- must match docs/03-data-model.md.
-- Published: never edit this file again, write 0018 instead (CLAUDE.md §7).

CREATE TABLE pending_questions_widened (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL,   -- relation|remind_when|which_reminder|undo
  relation_id  TEXT,            -- relations(id); deliberately NOT a foreign key; NULL for a reminder question
  unit_id      TEXT,            -- units(id) a reminder question is about; deliberately NOT a foreign key
  options      TEXT,            -- JSON the kind reads back; NULL for a relation question
  created_at   TEXT NOT NULL,   -- when the question was decided or asked
  asked_at     TEXT,            -- NULL = not yet surfaced in a digest
  resolved_at  TEXT,            -- NULL = still open
  resolution   TEXT             -- confirmed|rejected|expired|answered|declined|restored; NULL while open
);

INSERT INTO pending_questions_widened (id, kind, relation_id, created_at, asked_at, resolved_at, resolution)
SELECT id, kind, relation_id, created_at, asked_at, resolved_at, resolution FROM pending_questions;

DROP TABLE pending_questions;

ALTER TABLE pending_questions_widened RENAME TO pending_questions;

-- The digest's queue: unasked, oldest first.
CREATE INDEX idx_pending_questions_unasked ON pending_questions(created_at)
  WHERE asked_at IS NULL AND resolved_at IS NULL;

-- The disambiguation pool and the expiry sweep: asked, unanswered.
CREATE INDEX idx_pending_questions_open ON pending_questions(asked_at)
  WHERE asked_at IS NOT NULL AND resolved_at IS NULL;

# Archive report — `fix-recurring-referent-rearm`

**Closed**: 2026-11-10. **`main` at archive**: `b771eaf2`. The fix merged as PR #450.
**Verify**: not re-run for this archive; the evidence is the merged PR and a `tasks.md` with every
item ticked.

## What shipped

A recurring reminder is never re-armed from its anchor as a one-shot, and a remind-me of one
says it already repeats.

| PR | Branch | What |
|---|---|---|
| #450 | `fix/recurring-referent-rearm` | `prospection.FollowAsked` keeps a live recurrence; `brain.remindRecurring`; the reply |

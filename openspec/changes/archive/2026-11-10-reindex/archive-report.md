# Archive report — `reindex`

**Closed**: 2026-11-10. **`main` at archive**: `b771eaf2`, the merge of PR #451. **Verify**: not
re-run for this archive; the evidence is the merged PR and a `tasks.md` with every item ticked.
The code is on `main` and not yet in a tagged release; v0.8.0 is the first to carry it.

## What shipped

`nooma reindex` (M6 slice D2): it embeds each live unit lacking the configured model's vector
beside its others, resumable from the data, asks first unless `--yes`, takes the vault lock, and
rebuilds the word index. Doctor's FAILs name it.

| PR | Branch | What |
|---|---|---|
| #451 | `feat/reindex` | the port method, `brain.ReindexService`, the CLI, doctor wording, docs |

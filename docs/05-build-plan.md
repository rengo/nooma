# 05 — Build plan (v1)

Milestone order. Each one ends in something **runnable and demonstrable**, with tests.
Cross-cutting rule: the cognitive core is pure services behind interfaces (repos, providers,
channels) — unit tests touch neither SQLite nor the network; integration tests do (against a
real temporary vault). See [`06-harness.md`](06-harness.md).

## M0 — Skeleton: binary + vault

Prior decisions: **[ADR-0001](adr/0001-sqlite-driver.md)** (SQLite driver, closed
2026-07-28).

- ~~ADR-0001 spike~~ — **done**. `ncruces/go-sqlite3` accepted, sqlite-vec dropped, vector
  proximity is a brute-force dot product in Go.
- Go repo layout (`cmd/nooma`, `internal/...`), config loader (yml + .env), vault resolution
  (arg → `$NOOMA_VAULT` → upward search from the working directory → `~/.nooma/`, see
  [`01-architecture.md`](01-architecture.md)), single-writer lockfile.
- Embedded migrations + `PRAGMA user_version`; creates the complete schema from
  [`03-data-model.md`](03-data-model.md).
- CLI: `init` (minimal wizard), `serve` (HTTP hello + UI placeholder), `status`, `version`,
  `doctor` (config + integrity_check).
- **Demo**: `nooma init && nooma serve`. **Met on Linux (2026-07-30, PRs #18–#38) and on Windows
  (2026-07-30, PR #40).** Both are *run*, not inferred: `integration` and `e2e` execute the L3 and L4
  suites on `ubuntu-latest`, `integration (windows)` and `e2e (windows)` execute them on
  `windows-latest`, and all four are required checks on every PR.

  **`darwin` and every ARM target have build coverage only**, and the distinction is the one
  [ADR-0013](adr/0013-cross-compile-targets.md)'s seven targets exist to keep visible: cross-compiling
  proves the code *builds* for a target, never that it *behaves* there. `darwin` shares the unix code
  path with Linux, which is a reason to expect it to work, not evidence that it does — `windows/amd64`
  cross-compiled green from the day the harness landed while the store could not open a vault there at
  all. Naming a runner for macOS and ARM is scheduled with the release work, not with M0.

  One behavior is **unverified on Windows** and stated rather than implied: that `nooma serve` exits
  with status zero and releases the vault lock on Ctrl+C. The test harness cannot deliver an interrupt
  to another process there — Windows has no POSIX signals, and a console Ctrl+C needs the child in its
  own process group plus `GenerateConsoleCtrlEvent`. Everything else about the lock is covered by tests
  that do run there. Tracked in `openspec/changes/m0-skeleton/tasks.md` §7.7.

## M1 — Capture and recall

Prior decisions: **[ADR-0002](adr/0002-default-llm-preset.md)** (LLM preset),
**[ADR-0003](adr/0003-embeddings.md)** (embeddings),
**[ADR-0005](adr/0005-v1-scope.md)** (scope),
**[ADR-0010](adr/0010-hybrid-recall-fusion.md)** (fusion),
**[ADR-0012](adr/0012-vector-proximity-search.md)** (vector proximity).

- `LLMProvider` / `EmbeddingProvider` interfaces + implementations (anthropic, openai, ollama).
  `tasks:` config routing task → provider.
- Capture pipeline: classify (the complete taxonomy from
  [`02-cognitive-core.md`](02-cognitive-core.md) §5, with per-field degradation to null), unit
  persistence, embedding + FTS sync.
- Hybrid recall (RRF) + dedup/relation judge with persist/surface thresholds.
- In-place correction edits + signal.
- HTTP API: capture, recall, read-only units.
- **`nooma init`'s two first-class paths** — Cloud (recommended) and Ollama — writing a real
  `providers:` and `tasks:` block instead of the commented placeholder M0 ships, and never writing
  a secret: the config holds `api_key_env`, the *name* of an environment variable.
- **`nooma doctor`'s structured-JSON quality gate**: send a fixed prompt set to the provider
  configured for each task and verify the returned JSON validates. A failure names the provider as
  unsuitable **for that task**, never in general — a model can be excellent at chat and bad at
  JSON, and the user has to see that difference. Its prompt corpus is the same one that feeds the
  test golden files ([`06-harness.md`](06-harness.md) §5): written once, used twice.
- **Demo**: capture via API/CLI, ask "what do you know about X?" and get a real recall. **Met on
  Linux and Windows (2026-08-03, PR `feat/demo`).** `TestDemoCaptureAskCorrectionEndToEnd`
  (`test/e2e/demo_test.go`) is *run*, not inferred, by the same required checks M0's own bullet
  above names: `e2e` on `ubuntu-latest`, `e2e (windows)` on `windows-latest`, both on every PR. It
  walks one vault through the full sequence in the order a user would: capture through the HTTP
  API, capture through the compiled `nooma capture` CLI, a `/recall` query phrased as the demo's
  own question, and one correction landing on the unit the query found — the composition no single
  link's own narrower test (13d, 14a) proves by itself. Confirmed to fail naming the specific step
  broken, not vaguely: three break/revert experiments (the API capture's status code, the
  `/recall` query being ignored, the correction's explicit referent being dropped) each produced a
  failure at the exact step broken, never at an unrelated assertion. The same sequence was also
  walked once by hand against the real compiled binary, driven by shell commands rather than test
  code, confirming the L4 test is not the only witness.

  **Walked against a live provider on 2026-08-04, and that is what closed M1.** The bullet above
  was true and insufficient: the L4 demo proves the wiring, the sequencing and the shapes against a
  scripted fake, and this section already said the first real confirmation would be a human running
  the Cloud path with a live key. That run found **four defects, none of which any test in this
  repository could have caught**, and all four are fixed (PRs #129–#132):

  1. `Salvage` rejected a markdown-fenced preamble — a shape some models return by default.
  2. `doctor`'s quality gate sent the corpus's 60-byte fake-replay identifiers instead of the
     1550-byte prompt production builds. **It could never have passed against any provider.**
  3. The relation corpus's candidate ids (`cand-duplicate`, `cand-unrelated`, …) named the expected
     answer inside the prompt. Four of five passes were the model copying a substring.
  4. The classify prompt never told a correction to carry the corrected **value**, so a live model
     returned no date and the correction overwrote the unit's body while leaving the wrong date.

  What the live run then confirmed, on a vault created by `nooma init`'s own Cloud path with a real
  OpenAI key: `nooma doctor` green on all eight checks including the quality gate over all 21 corpus
  prompts; `nooma capture` storing units with vectors; `POST /recall` answering with
  `semantic_leg_available: true`; and a correction moving `event_at` from the 14th to the 15th
  **while leaving `content` untouched** — §5 step 4's one-field rule, observed rather than asserted.

  **One honest limit, stated because it will look like a bug to whoever hits it.** The gate sends
  each prompt exactly once, deliberately: a retry that turns a flaky provider green is worse
  information than one honest sample. So `doctor` is not deterministic — during this verification a
  case failed once and passed on re-run, and the message it returned was valid on three subsequent
  hand-checks. A single isolated failure can be the model having a bad moment; the same case failing
  twice is not.

  **What this demo does not cover, stated rather than implied — the same discipline M0's own bullet
  set:**
  - **The provider is a scripted-replay fake, not a live model.** Both the automated test and the
    by-hand walkthrough above point `nooma.yml` at an in-process HTTP server that returns fixed,
    hand-written JSON per request — the same posture every other L4 test in this repository already
    takes (non-negotiable #5). This proves the wiring, the sequencing, and the response shapes; it
    proves nothing about whether a real Anthropic/OpenAI/Ollama endpoint classifies well. The first
    real confirmation of that is a human running the wizard's Cloud path with a live key — the same
    limit `design.md`'s own §8 risk table already states for PR 17's wire shape.
  - **No single test walks the wizard through to the ask and the correction as one continuous
    path.** `TestInitCloudPathWizardVaultEmbedsACaptureThroughTheRealBinary`
    (`test/e2e/init_cloud_test.go`, PR 15) already proves R4.2's own MUST — a wizard-written Cloud
    vault is "immediately usable by the capture pipeline," asserting a capture against it actually
    stores a vector (`embedded: true`). This demo's own `TestDemoCaptureAskCorrectionEndToEnd`
    proves the ask and the correction, but starts from a directly-written config, not the wizard's
    own output — the same shortcut every L4 test since PR 13d already takes. Both ends of R4.2's
    claim are proven at L4; the seam between them — a wizard-written vault feeding straight into an
    ask and a correction — is covered by two tests, not one.
  - **`darwin` and every ARM target still have build coverage only** (ADR-0013) — unchanged from
    M0, and this milestone adds no runner for either.
  - **`.env`'s `0600` still means nothing on Windows** (present since M0, surfaced by PR 15,
    `docs/01-architecture.md`'s own note) — a vault holding a real credential is not
    filesystem-protected there the way it is on Linux/macOS.
  - **No case anywhere in this demo is a `timer` or a `recurring_reminder`** (R3.3, Q3a's own "the
    demo must not be shown a timer") — both captures classify as `task`, by construction of the
    fixed fake responses driving them, and the correction never changes that.

The last two are [ADR-0002](adr/0002-default-llm-preset.md)'s own deliverables, and they were
missing from this list until 2026-07-31 — the ADR was `Accepted` on 2026-07-27 with no milestone
owning either. They land in M1 because M1 is where providers become real: a wizard that offers to
configure a provider before any provider exists would be offering a promise, and a `doctor` gate
that grades JSON quality needs something to grade.

## M2 — Sleep and weight

Prior decisions: **[ADR-0009](adr/0009-scheduler-downtime.md)** (downtime).

- `effective_weight` + priority + the two focuses + hysteresis (pure functions, HEAVILY tested).
- In-process scheduler (cron + boot catch-up per ADR-0009).
- Nightly consolidation: the 8 phases in order, each individually invocable
  (`nooma consolidate`). `decision_log` in every phase with an effect.
- **Demo**: a vault with simulated weeks of data — cold things get archived, related things get
  connected, beliefs get derived; the decision_log tells the story. **Met on Linux and Windows
  (2026-08-19, PR #190).** `TestDemo_DecisionLogTellsTheStory` (`test/e2e/consolidation_demo_test.go`)
  is *run*, not inferred, by the same required checks M0's and M1's own bullets name: `e2e` on
  `ubuntu-latest`, `e2e (windows)` on `windows-latest`, both on every PR. It builds the corpus by
  driving the real capture path under a stepping fake clock — hand-authored rows never populate the
  vector index or the FTS `connect` needs — then runs one consolidation pass and asserts, through
  `DecisionLog.Since` alone, one legible row for archive, connect and derive, each `Rationale`
  naming the specific unit, relation or belief.

  **What this demo does not cover, stated rather than implied.** `consolidation.ProposeRelation`
  trusts the judge's own `TargetUnitID` without cross-checking it against the candidate the search
  returned (pre-existing, out of `m2d`'s scope). The demo proves connect's search *presented* the
  expected target — it anchors on the candidate line `JudgePrompt` actually rendered — but it does
  not prove the pipeline would reject a judge naming a unit the search never offered. Recorded as
  its own future work unit rather than closed on the chain's last link.

## M3 — The mouth: Telegram + prospection

Prior decisions: **[ADR-0006](adr/0006-v1-channel-telegram.md)** (channel),
**[ADR-0014](adr/0014-telegram-transport.md)** (transport).

- Telegram adapter (channel interface, `allowed_chat_ids`), over **long polling** — Nooma reaches
  Telegram and Telegram never reaches Nooma, so the channel opens no inbound port
  ([ADR-0014](adr/0014-telegram-transport.md)). A late delivery after the process was down is a
  normal case for the trigger work below, not an error.
- Triggers: armed at capture (dated events, recurring ones), due scan, digest with cadence +
  `current_state` gates, interruptive push ≥ 0.7 + quiet hours.
- Ephemeral timers end to end (arm, list, cancel, fire with rephrasing).
- Conversational check-ins: goal nudge, uncertain relation confirmation, state ("feeling
  loaded?"), task check-in — the orthogonal classify fields from §5. **Correction (M5):** the
  goal nudge was never delivered in M3. `pattern_eval` only logged a stagnant goal every night,
  and a goal answer could not bind in a chat. It is delivered and answered since M5 link 4
  (ADR-0054).
- **Demo**: "remind me in 15 min about X" over Telegram, and a real morning digest.

**M3 closed 2026-08-24**, across four chained changes: `m3a-prospection` (when to speak),
`m3b-trigger-timer` (what comes due, and writing it down), `m3c-telegram` (a mouth and an ear), and
`m3d-delivery-demo` (speaking first, and hearing the answer). The demo above runs as
`test/e2e/m3_demo_test.go` — one vault and one simulated day carrying a pushed trigger, a held one
arriving in the morning digest, and a timer worded at delivery that says it was late.

Two items on this list were **deliberately not closed**, and were named rather than left to be
noticed. **One of them is now closed.**

A timer's **list and cancel** from chat was M4's surface rather than M3's: doc 02 §8 promised
both, and `ports.TimerRepo` declared neither, because a method with no caller is what this
repository refuses to ship. **It closed on 2026-10-26** with `m4f`'s chat half (ADR-0051):
`TimerRepo.Pending` lists the live timers into every prompt, and a cancel moves the one it names
through that list to `cancelled`. The UI's list and cancel shipped with `m4f`'s UI half
(2026-10-29): `/ui/timers` cancels through the same transition.

The other — a **relation confirmation** that knew how to reject a relation but not yet *which*
relation an inbound answer was about (`m3d` finding J24) — **closed on 2026-09-16 with
`m3e-pending-question`**, a fifth chained change landed after M3's own close. The conversational
state neither M2 nor M3 had built turned out not to be conversational state at all: the answer is
disambiguated against a `pending_questions` store, never against the model, because a model asked
to name an id can name a plausible wrong one and the wrong pick for `relation_outcome: rejected` is
a deleted relation. That change also gave **I09** its first real conformance test. Its archive is
`openspec/changes/archive/2026-09-16-m3e-pending-question/`.

## M4 — The mirror: complete UI

Prior decisions: **[ADR-0007](adr/0007-http-auth.md)** (auth),
**[ADR-0008](adr/0008-ui-stack.md)** (UI stack),
**[ADR-0018](adr/0018-css-approach.md)** (CSS),
**[ADR-0050](adr/0050-the-graph-is-drawn-on-the-server.md)** (the graph, drawn on the server; supersedes ADR-0019).

- All the views from [`01-architecture.md`](01-architecture.md) Layer 2: today/focus, capture,
  units (browse/search/filter), graph (with edge curation over a bounded neighbourhood),
  beliefs (edit/delete → signals), activity, admin.
- Auth token when bind ≠ localhost.
- **Demo**: a fully usable product without touching the terminal.

## M5 — The learner

- `learning_signals` emitted from ALL surfaces (chat + UI).
- The `learn` pass: per-type relation thresholds + goal cadence with cooldown.
- Natural-language summary (UI + API) of what was learned, correctable.
- **Demo**: reject 6 `same_topic` connections → the threshold rises and the decision_log
  explains it.

**Shipped** (2026-10-29), as a stacked-to-main chain:

| Link | What | State |
|---|---|---|
| 0 | The judge prompt: a shared day is not a relation, measured by a recorded judge set | Shipped |
| 1 | Signals from every surface: typed relation signals, `nudge_*` on every check-in verdict, the pre-M5 graph deletions typed by migration 0013 ([ADR-0052](adr/0052-every-verdict-is-a-typed-signal.md), I47) | Shipped |
| 2a | One rule reads a judgment (`relation.Propose`) for capture, connect and the judge set, link 0's review folds; connect now records a duplicate as capture does | Shipped |
| 2b | The relation rule, pure (`learning.StepRelation`, [ADR-0053](adr/0053-a-relation-bar-moves-one-step-on-fresh-evidence.md)) | Shipped |
| 2c | The `learn` slot runs the rule: the type's origin and last change stored (migration 0014), one `decision_log` row per change with its evidence, I48 and the demo | Shipped |
| 3 | A relation below its type's persist bar is dormant at read time: hidden from the graph, the unit page, focus adjacency, curation and the question queue, never deleted (I49) | Shipped |
| 4a | A goal check-in is answered by naming it (ADR-0054, I50) | Shipped |
| 4b | Goal check-ins delivered: `pattern_eval` arms one per stagnant goal at most once per `goal_stagnation_days`, twice that after a decline, and the morning digest asks it (I51) | Shipped |
| 5 | Goal cadence learned from how goal check-ins closed, pinned by an Admin save ([ADR-0055](adr/0055-goal-cadence-learns-from-answers-and-an-admin-save-pins-it.md), I52) | Shipped |
| 6a | A learned value pinned and released in the stores, the evidence before a release set aside (#416, [ADR-0056](adr/0056-an-undo-pins-and-a-release-starts-the-evidence-afresh.md)) | Shipped |
| 6b | The summary of what was learned, its undo and its release, in brain (#418, I53) | Shipped |
| 6c | `/ui/learning` and `GET /learning`: the summary read from the UI and the API, undone and released from the UI | Shipped |

## M6 — Release polish

Prior decisions: **[ADR-0004](adr/0004-license.md)** (license),
**[ADR-0015](adr/0015-versioning.md)** (versioning).

- `nooma export` / `import` (.noomabundle), complete `doctor` (providers, hardware, channels),
  embedding `reindex`. The hot backup is not here: `nooma backup` shipped ahead of M6 for the
  server deployment ([ADR-0049](adr/0049-backup-is-a-built-in-snapshot.md)), and the bundle
  stays M6's.
- Goreleaser / multi-platform binary CI, public README, license.
- **Demo**: installable release used by a stranger without help.

| Slice | What | State |
|---|---|---|
| F | The release pipeline: a `v*` tag builds ADR-0013's seven targets, a cosign-signed `checksums.txt`, the GitHub Release and `ghcr.io/rengo/nooma` for three Linux platforms; the server pulls the image ([ADR-0060](adr/0060-releases-are-built-by-goreleaser-on-a-tag.md)) | Shipped (#421, first release v0.5.0) |
| B | `nooma doctor` reads the vault read-only and never migrates it (I55); its schema check reports behind or ahead; the lock holder is reported; coverage counts the live units lacking the configured model's vector; the word index is checked against units; serve warns at boot ([ADR-0059](adr/0059-doctor-reads-the-vault-and-never-writes-it.md)) | Shipped (#425) |
| C1 | `nooma export`: a `.noomabundle` zip of the database snapshot, `nooma.yml` and attachments with a manifest of sizes and sha256s, never `.env`; written beside serve, re-read against its manifest, nothing left on failure (I54, [ADR-0057](adr/0057-a-bundle-is-a-checked-zip-of-the-vault.md)) | Shipped (#426) |
| C2a | `bundle.Verify` refuses a hostile bundle: a link or directory, names equal once case is folded, Windows-reserved names, an oversized manifest, an entry larger than declared | Shipped (#427) |
| C2b | `nooma import`: a new vault from a bundle, never over an existing one; refusals before any write (not empty, a newer format or schema, too little space), checked again as it unpacks, an older bundle migrated, the word index rebuilt, Telegram off in the copy | Shipped (#428, released in v0.6.0) |
| D1 | One vector per unit per model: migration 0016 keys `unit_embeddings` by `(unit_id, model)`, keeping every row; a write under one model keeps the unit's other vectors ([ADR-0058](adr/0058-a-unit-holds-one-vector-per-model.md), I21) | Shipped (#429) |
| D2 | `nooma reindex`: embeds each live unit lacking the configured model's vector beside its others, resumable from the data, a refused unit retried by the next run; asks first unless `--yes`; takes the vault lock, so refuses beside serve; rebuilds the word index; doctor's FAILs name it (I21, ADR-0058 point 4, ADR-0059 point 6) | Shipped (#451) |
| V | A Telegram voice note transcribed by `audio_transcription` and read as typed text, the audio never kept; moved before v1 by the client on 2026-10-30 ([ADR-0062](adr/0062-a-voice-note-is-read-as-its-transcript.md), I58) | Shipped (#432 and #434, released in v0.7.0; a voice note ending in chit-chat is not echoed, #449, v0.7.1) |

## After v1

Multi-format perception + measurements + tracking UI (v2) → voice beyond Telegram's voice
notes, which moved before v1 (M6 row V) → multi-tenant mode → extra channels. None of this constrains the v1 design: the seams are
already there (perception door with shape-based routing, `measurements` in the schema,
channel = adapter).

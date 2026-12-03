# 06 — Build harness

This document defines **how Nooma gets built**: layout, dependency rules, test taxonomy,
automated gates, and conventions. It does not describe what the brain does (that is
[`02-cognitive-core.md`](02-cognitive-core.md)) but what must be true of every line written.

Guiding principle: **rules a machine does not execute are not rules, they are intentions.**
Everything this document declares is either verified by CI, or explicitly accepted as human
discipline — and it says which.

---

## 1. The dependency rule

The cognitive core does not know that SQLite, HTTP, Telegram, or an LLM exist. It takes data,
returns decisions. Everything else is an adapter around it.

This is not architectural purism: it is the precondition for the brain's decisions — the only
hard part of this project — to be testable in milliseconds and without a network.

```
nooma/
├── cmd/nooma/              # main + CLI. The only place that does wiring
├── internal/
│   ├── core/               # THE BRAIN. Pure functions. Zero I/O
│   │   ├── unit/           # the unit, types, status transitions
│   │   ├── classify/       # the classification taxonomy, tolerant decoding
│   │   ├── weight/         # effective_weight, decay, boost, spreading
│   │   ├── focus/          # priority, the two focuses, hysteresis
│   │   ├── recall/         # RRF fusion
│   │   ├── relation/       # persist/surface thresholds, uncertain band
│   │   ├── graph/          # the graph view's bounded neighbourhood and its ring layout
│   │   ├── correction/     # referent gate, edit plan (doc 02 §5 step 4)
│   │   ├── consolidation/  # the decision logic of each of the 9 phases
│   │   ├── prospection/    # staleness, quiet hours, digest vs push, recurrence
│   │   ├── selfmodel/      # beliefs, current_state
│   │   └── learning/       # signals → knob adjustment
│   ├── ports/              # interfaces: repos, providers, channels, Clock, IDGen
│   ├── brain/              # services orchestrating core + ports (capture, consolidate…)
│   ├── reading/            # NOT core: rebuilds, hashes and judges a reminder phrasing's prompt and response for doctor and the replay test (ADR-0033)
│   ├── store/              # SQLite: migrations, repos, vec, fts, lockfile
│   ├── providers/          # anthropic, openai, ollama, whisper
│   ├── channels/           # telegram, whatsapp (disabled)
│   ├── httpapi/            # handlers, auth (ADR-0007)
│   ├── ui/                 # templ + htmx + embedded assets (ADR-0008)
│   ├── scheduler/          # in-process cron, boot catch-up (ADR-0009)
│   └── config/             # yml + .env, vault resolution
├── docs/
├── test/
│   ├── conformance/        # L2: doc-02 invariants, no build tag
│   ├── integration/        # L3: migrations, FTS5, transactions, lockfile (tag: integration)
│   └── e2e/                # L4: the compiled binary end to end (tag: e2e)
├── testdata/               # golden sets and fixtures
├── scripts/                # verification scripts invoked by make targets
└── .github/workflows/
```

### `core/` vs `brain/`

The distinction that makes this work:

- **`core/`** holds the **decision**: "does this overdue trigger fire or expire?", "which units
  enter the focus?", "does this relation get persisted?". Data in, data out.
- **`brain/`** holds the **orchestration**: read from the repo, call `core`, write the result,
  record in `decision_log`, publish the event to the channel.

The 9 consolidation phases live split: each phase's logic in `core/consolidation`, the pass
that runs them in order and persists in `brain/`.

### How it is enforced

In `golangci-lint`, not in code review:

- **`depguard`** — `internal/core/**` may not import `internal/store`, `internal/providers`,
  `internal/httpapi`, `database/sql`, `net/http`, or any external dependency that is not pure
  computation stdlib. Non-test code may not import `internal/store/sqlite/sqlitetest`
  (rule `sqlitetest-tests-only`): it seeds rows no port can write, and stays test-only.
- **`forbidigo`** — inside `internal/core/**`, `time.Now`, `time.Since`, `rand.`, `uuid.New`,
  and `os.Getenv` are forbidden. See §2.

A PR that violates the dependency rule never reaches review: the lint does not pass.

---

## 2. The clock is a port

**No function in `core/` calls `time.Now()`.** The current instant arrives as a plain
parameter. Same for identifiers and any source of randomness.

```go
// internal/ports
type Clock interface { Now() time.Time }
type IDGen interface { New() string }
```

**`core/` does not import `ports` either.** The ports are consumed by `brain/`, which reads
the clock **once** at the start of an operation and passes the resulting `time.Time` down into
the core:

```go
// brain/ reads the clock once...
now := s.clock.Now()
// ...and core decides as a pure function of its arguments
decision := prospection.EvaluateTrigger(trigger, now, thresholds)
```

This is stricter than "inject a Clock" and better for two reasons. A core function is a pure
function of its arguments, with nothing to stub. And one decision gets exactly **one** instant:
a core that held a `Clock` could call `Now()` twice mid-decision and compare two different
"nows" — a real bug class that this rule makes unrepresentable.

The `depguard` allow-list enforces it: `internal/core/**` may import the standard library and
its own packages, nothing else.

This is **not** a style preference. Look at how much of Nooma's behavior is a function of time:

decay and `effective_weight` · temporal urgency in priority · `incomplete` units expiring at
24 h · trigger `fire_at` · the boot staleness gate (6 h / 3 h) · quiet hours · event lead time
· yearly, monthly, daily and weekly recurrence · digest cadence · `goal_stagnation_days` · the learning
module's cooldown · the incremental `learn` checkpoint

That is nearly everything. A `time.Now()` scattered through the core turns every one of those
behaviors into something you can only test by waiting.

And there is a concrete consequence already written into the plan: **the M2 demo is "a vault
with simulated weeks of data"**. That demo is literally impossible without an injected clock.
It is not a testing convenience — it is a product requirement we already committed to.

The user's timezone follows the same rule: it is vault data passed in as a parameter, never
read from the operating system inside the core.

---

## 3. Test taxonomy

Four levels, with different costs and triggers. The rule: **a test lives at the cheapest level
where it still proves something real.**

| Level | Where | Build tag | Touches | When it runs |
|---|---|---|---|---|
| **L1 — Pure** | next to the code under test | none | nothing real: no vault, no binary, no network — fakes only | Always. Milliseconds |
| **L2 — Conformance** | `test/conformance/` | none | `core` + `brain` with fakes | Always |
| **L3 — Integration** | `test/integration/` | `integration` | a real temporary SQLite vault | In CI and on demand |
| **L4 — Smoke E2E** | `test/e2e/` | `e2e` | the compiled binary | In CI, before release |

- **L1** covers the pure functions **and every adapter tested against fakes**. Hard coverage
  floor: **≥ 90 % in `internal/core/`** and nowhere else. There is no global coverage floor —
  global coverage is a metric you satisfy by writing useless getter tests.

  This row used to read *"next to the `core/` code"*, and that had stopped being true before it
  was noticed: `internal/httpapi/` has carried seven untagged `httptest` suites since M1, and
  none of the four rows described them. What defines L1 is not the directory — it is **cost and
  isolation**: untagged, always-run, touching nothing real. `internal/core/` is the strictest
  inhabitant of that tier, not its boundary.
- **L2** is the level this project needs and almost no project has. See §4.
- **L3** verifies what only SQLite can disprove: migrations, FTS5 registration and
  synchronization, transactions, the single-writer lockfile. Each test starts from an empty
  temporary vault.
- **L4** compiles the binary and walks the user path: `nooma init`, `nooma serve`, a capture
  via API, a recall, `nooma doctor`, `nooma export`.

**No test reaches a real vault.** A command given no vault resolves one: `NOOMA_VAULT`, then the
working directory and its parents, then `~/.nooma`. On 2026-10-30 a test ran `nooma reindex`
with no vault, resolution found the maintainer's real one, and the command migrated and
rewrote it. So every package whose tests run commands as the binary would (`cmd/nooma`,
`test/e2e`) starts in `test/support/sandbox`'s `TestMain`. It sets `HOME` (with `USERPROFILE`,
the XDG and Windows app-data variables, and the temporary directory) to a throwaway folder, and
`NOOMA_VAULT` to a folder that is not a vault, so a command given none stops at resolution's first
step. A test that needs a vault names one or sets `NOOMA_VAULT` to it. **In a sandboxed package,
`NOOMA_VAULT` is never empty in a test's own process**: empty, resolution walks up the working
directory's parents and can find a `*.nooma` folder there before it ever reaches `HOME`. Only a
child process may get an empty one, to exercise resolution, and a test file builds it only through
`sandbox.Child`, which gives it its own `HOME` and, unless the test chose one, a working directory
under the sandbox's temporary folder (the gate cannot see a helper that builds one, below).
`TestSandbox_AVaultlessCommandNeverReachesAHomeVault` proves it: a vault planted in the
sandbox's `~/.nooma` is never opened. A new package that runs commands gets the same `TestMain`,
and a gate says so.
`TestSandboxGate_TheTreeHasNoUnsandboxedCommandTests` (`test/harness`) reads every `_test.go`, and
the imports of the non-test files under `test/support`. It is default-deny, so it never has to
recognise a command that runs nooma: a package fails unless a `TestMain` in it calls `Main` on the
sandbox package (found by import path, under any alias) when its tests import `os/exec`, import
`internal/config`, import a non-test package under `test/support` that imports `os/exec` or
`internal/config` (directly or through another; the sandbox package is one, which is how a test
that only calls `Child` is found), sit in such a package, or are a `package main` under `cmd/`. A
package that execs something harmless pays for a throwaway `HOME` and nothing else; a false
negative is what corrupted the vault. `sandbox.Child` panics outside `Main`, so a child never
starts with the machine's temporary folder. The gate also fails on a test that sets `NOOMA_VAULT`
to an empty string (a literal, or a constant in the same file, local ones included), unsets it,
calls `os.Clearenv`, or has the literal `"NOOMA_VAULT="` as a whole element of a list or an
argument to `append`, instead of calling `sandbox.Child`; `"NOOMA_VAULT="+v` or the literal as an
argument to another call (`strings.HasPrefix`) is not reported.

What it does not see: a helper outside `test/support` that runs a command; a `test/support`
helper that empties `NOOMA_VAULT` (`os.Setenv`, `os.Clearenv`, an entry it builds) and hands the
result to a test, so the rule above holds for what a test file does and not for what a helper
does; `os.StartProcess`, `syscall.ForkExec`, `syscall.StartProcess` and `syscall.Exec`, which need
only `os` or `syscall`; `package config` calling `ResolveVault` directly; `os` under an import
alias; a key or value held in a variable, a map-built environment, or a constant from another
file; deliberate evasion (a split literal, a child given `[]string{"PATH=/bin"}`, which has
neither vault nor `HOME`, or an environment filtered by prefix); and build tags (a `TestMain`
behind a tag counts for the whole directory). It also reports, loudly and wrongly, a `TestMain`
that reaches `Main` through a local helper, a dot import of the sandbox package, `"NOOMA_VAULT="`
as a whole element of a list that only compares, and a key constant shadowed in another function
(constants are resolved without scope). It skips `.claude/worktrees`, which holds other agents'
copies of the tree.

### The UI is L1, and the stack is why

`internal/ui/` needs no level of its own. The UI is server-side rendered
([ADR-0008](adr/0008-ui-stack.md)), so **an htmx interaction is an HTTP request that returns a
fragment of HTML** — there is no client-side state to inspect. Filtering `/ui/units`, confirming
a relation, paginating: each one is a request, a response, and an assertion on the markup that
came back. That is the same test `internal/httpapi/` has been writing since M1, against the same
`httptest`, at the same tier.

Two things that would otherwise need tests do not:

- **Template errors never reach a test.** `templ` catches them at compile time; the gate that
  proves the committed `_templ.go` files are current already runs on every PR (§6). That was the
  entire argument for choosing `templ` over `html/template`.
- **Styling is not tested at all.** Hand-written CSS ([ADR-0018](adr/0018-css-approach.md)) has
  no behavior to assert. A test that pins a class name pins a decision nobody made.

Assert on **structure and behavior** — that the response lists the expected unit ids, that an
`hx-get` points at the endpoint that serves it — never on the whole rendered document. A golden
of a complete page churns on every CSS class change, and a golden that gets regenerated without
being read is worse than no golden: it reports "reviewed" for something nobody looked at.

**L4 gains the UI's own path**: `nooma serve`, then `GET /ui`, and the token handshake from
[ADR-0007](adr/0007-http-auth.md) once a token is configured. It proves the UI boots and
authenticates, nothing more — the behavior itself is already proven at L1, cheaper.

### The graph is L1 too

The graph view draws SVG on the server and adds no JavaScript
([ADR-0050](adr/0050-the-graph-is-drawn-on-the-server.md), superseding ADR-0019's Cytoscape.js
island, which would have been the one surface no test could reach without a browser). Which units
and relations it shows and where each is drawn are pure functions in `internal/core/graph`, tested
at L1; the SVG it renders is a golden of that fragment alone, never of the page around it. If a
JavaScript renderer is ever added over the same neighbourhood, the gates it needs are that
decision's to write.

No level calls an LLM or an external API. Ever. Providers are served from fixtures (§5). A test
that depends on the network is a test that will fail on a Tuesday with nobody having touched
anything, and three weeks later the team has learned to ignore a red CI.

---

## 4. Conformance: `02-cognitive-core.md` made executable

The README declares doc 02 the source of truth for behavior. Today it is prose. Prose nobody
executes drifts from the code — always, without exception, in every project.

The conformance suite turns the **hard invariants** of doc 02 into tests. Each test carries in
its name the section it verifies, and **it is written before the implementation that satisfies
it.**

A hard invariant is a binary claim about behavior, independent of the calibratable numbers.
Initial extraction:

| # | Invariant | Doc 02 |
|---|---|---|
| I01 | `status='focus'` does not exist. Focus is a query, never persisted. The previous focus lives only in one `brain.FocusKeeper`'s memory: `TestI01_IncumbentDoesNotSurviveAFreshService` builds a fresh keeper over the same vault and finds nothing held, and `TestBrain_DeclaresNoPackageLevelVar` keeps it from living in a package variable | §3 |
| I02 | Every LIVE read surface excludes `superseded` and `incomplete` | §1 |
| I03 | Nothing is deleted: archiving is a state transition. No path emits `DELETE` on `units` or `self_beliefs` (a belief is retired, never removed: the user's delete is a status write, `active` to `retired`) | §1, §10 |
| I04 | A timer is never a unit: no weight, no decay, no graph, no beliefs | §8 |
| I05 | `effective_weight` is computed on read; decay is not written on every read | §2 |
| I06 | An `incomplete` unit has no embedding until promoted | §1, doc 03 |
| I07 | A relation is unique per `(from, to, type)` | §4 |
| I08 | Confidence < `min_confidence_to_persist` → the relation is not stored | §4 |
| I09 | The `[persist, surface)` band → stored **and** asked about in the digest; answered from Today by the question's id, read from the store, never by a relation the page names (`TestI09_TodaysQuestionCarriesItsIDToBothAnswers`, `TestI09_AYesFromTodayConfirmsTheRelationItsQuestionNames`, `TestI09_ANoFromTodayDeletesTheRelationAfterItsSignal`), and acts on the relation its question names, not on the question waiting first (`TestI09_AnAnswerActsOnTheRelationItsQuestionNames`); an id not open (answered, unknown, its relation gone or dormant) answers 409 and writes nothing (`TestI09_AnAnswerToAQuestionNoLongerOpenChangesNothing`) | §4 |
| I10 | Rejecting a relation deletes it **and** emits `relation_reject` before deleting | §4, §9 |
| I11 | The 9 consolidation phases run in order, and `learn` is always last (`title` runs before it) | §6 |
| I12 | Every automatic decision with an effect writes to `decision_log`. Derive's retired shield is one: a skipped proposal writes `consolidate.derive.belief_skipped`, a retired belief left out of a night's comparison writes `consolidate.derive.retired_embed_failed`. A user's belief write is recorded too: an edit writes `belief.edited` before the content changes, a retirement writes `belief.retired`, and each emits its learning signal. A change to a vault setting writes `config.updated` after the config write. A relation confirmed from the graph writes `relation.confirmed` after the raise; one deleted from it writes `relation.rejected` before its signal and its delete | §11 |
| I13 | A `learning_signal` outlives the deletion of its target (no FK) | §9 |
| I14 | A malformed `classify` field degrades to null; it never aborts the classification | §5 |
| I15 | A trigger overdue past the threshold → `expired`, never `fired`. (`expired` with a `fired_at` is the other shape: a fired reminder that never reached the user and lapsed, I37). A one-shot reminder is expired only by a pass with a channel and a conversation; with a nil channel it is kept, a unit-less one included (`TestI15_OverdueExpiresWithAChannel`, `TestI15_OverdueIsKeptWithANilChannel`) | ADR-0009 |
| I16 | Nothing is delivered during quiet hours except the timer, an explicit instruction | §7 |
| I17 | Firing (or expiring) a recurring trigger arms the next occurrence, in the same write, pointing at the **same** unit; days pass and it keeps ringing on each occurrence, a missed stretch rings once | §7 |
| I18 | `event_at`, `created_at`, and `due_at` are never interchanged | §1 |
| I19 | A challenger must beat the incumbent by more than `hysteresis_margin`. `focus.Select`'s production caller is `brain.FocusKeeper.compute`, reached from `/ui`'s Today view: `TestI19_TodayHoldsIncumbentInsideMargin` | §3 |
| I20 | One active insight per metric; the previous one becomes `superseded` | §12, doc 03 |
| I21 | Every vector search filters on `model`; embeddings from two models never compare; a unit holds one vector per model, and a write under one model keeps its vector under another (`RunEmbeddingRepo`'s "a write under another model keeps the first model's vector", `TestEmbeddingRepo_KeepsEachModelsVector`), and migration 0016 kept every vector a vault held (`TestMigration0016KeysEmbeddingsByUnitAndModel`); the count of live units lacking a vector filters on it too, so a unit embedded under another model lacks the configured one (`RunEmbeddingRepo`, `TestEmbeddingRepo_CountsLiveUnitsLackingTheConfiguredModel`, `TestCheckVaultCoverage_CountsUnitsLackingTheConfiguredModel`); `nooma reindex` adds the configured model's vectors beside the old ones, each live unit lacking one embedded once, by id, an archived unit never (`TestI21_ReindexAddsTheModelsVectorsBesideTheOld`, `RunEmbeddingRepo`'s `LiveWithoutEmbedding`, `TestEmbeddingRepo_LiveWithoutEmbeddingExcludesArchived`); interrupted, it resumes without paying twice (`TestI21_AnInterruptedReindexResumesWithoutRepaying`); one run reaches every page of its work list, past a refusal on the boundary (`TestI21_AReindexReachesEveryPageOfTheWorkList`); a refused unit is passed and retried alone, three in a row stop the run (`TestI21_AReindexPassesARefusedUnitAndARerunRetriesItAlone`, `TestI21_AReindexStopsWhenTheProviderRefusesThreeInARow`); an answer under another model is never stored (`TestI21_AReindexNeverStoresAnotherModelsVector`) | §5 |
| I22 | Capture's own recall entrance, the standalone `/recall` route, and `/ui/units`' own search box are one mechanism, called with the same raw text, never `normalized_content`; with a scope its reading carries, the chat's answer is that mechanism's narrowed (I45, ADR-0048), and with none it is the same answer. The UI reaches brain only through the interface fields of `ui.Deps`, and a gate whitelists the method names they may expose by exact name: `Today`, `Browse`, `Detail`, `ForText`, `Capture` and, from `m4e`, `ByFacet`, `Edit` and `Retire` (the beliefs interface) and `Page` (the activity interface), from `ui-preferences` `Preferences` and `Save` (the preferences interface), from `m4e2` `View` and `Update` (the admin interface), and from `m4d` `Neighbourhood` (the graph interface) and `Confirm` and `Reject` (the relation curation interface), and from M5 `Undo` and `Release` (the learning interface, whose `View` is already listed), and from `m4f` `Live` and `Cancel` (the timers interface) and `ConfirmQuestion` and `RejectQuestion` (Today's question, answered by its id); each later UI slice adds its own names in its own PR | §5 |
| I23 | A correction's pre-image is recorded before its edit is applied; a failed audit write leaves the unit untouched. `/ui/activity` renders the pre-image read-only: its page holds no form that posts and no `hx-post` (`TestActivityView_HasNoMutatingForm`) | §5 step 4 |
| I24 | A weight write moves `weight` and `last_touched_at` together; neither is written alone | §2 |
| I25 | A capture that is not memory persists no unit and still answers: `chitchat` through the `chat` task, `out_of_scope` with a fixed refusal | §5, ADR-0021 |
| I26 | A capture is answered in the language its classification named; an absent or unknown language renders in the fallback, never in nothing | §5, ADR-0022 |
| I27 | Rendering `/ui`'s Today writes nothing to the vault: `surfaced_at` and `asked_at` are set only by the digest pass, never by a GET. Its in-memory incumbent is the one thing it does write, and its relation reads cover the members of the incumbent it holds and of the one it selects (the pending-digest mirror's P'). The other read views hold the same line: `TestUIReadViewsWriteNothing` and `TestUIReadViewsWriteNothing_ActivityGet` drive `GET /ui/beliefs` and `GET /ui/activity` over write-counting decorators of every repo their services hold | §7 |
| I28 | A capture that names its referent (the unit page's correction form, `POST /capture` with `unit_id`) is a correction of that unit whatever the classification's type: it persists no unit, arms nothing of its own (the referent's reminder follows its corrected date, I29), writes no relation and answers no open check-in (nudge, load hypothesis or relation question); it edits the unit or asks, and it always asks when the text read as `recall`, `chitchat`, `out_of_scope` or `timer`, or came back with no readable type (`TestI28_ExplicitReferentIsAlwaysACorrection`) | §5 step 4 |
| I29 | A correction that moves `event_at` or `due_at` rewrites the body's statement of the previous instant (its `YYYY-MM-DD` date token and the `HH:MM` time anchored to it; never a bare time, a range, a URL or a date glued inside a word or file name), in the same `correction.applied` row; one that moves an `event` unit's `event_at` leaves it exactly the armed triggers a fresh capture of that date arms (none when the date is past, and never a newly created at-once one, though a lead the night rule pulls to now is armed like any other), each move, creation or expiry recorded first, a changed `lead_minutes` under an unchanged `fire_at` being a move (`TestI29_CorrectedDateCarriesTheText`, `TestI29_CorrectedDateMovesTheReminder`); **an asked unit's reminder follows its instant, a task's `due_at` too**, a day alone kept at the date-only time, and a unit with no reminder row at any status may be armed at once by its first correction, never one that had a reminder (`TestI36_AnAskedReminderFollowsItsInstant`, `TestI36_ADayCorrectionKeepsADayOnlyReminderAtTheDateOnlyHour`, `TestI29_FirstArmingOfAnAskedUnitMayBeAtOnce`, `TestI29_SecondCorrectionNeverCreatesAtOnce`, `TestI29_ACorrectionAfterTheReminderRangNeverRingsAtOnce`, `TestI36_UnaskedTaskDueAtEditMovesNothing`, `TestFirstAsked`); the due scan holds a reminder armed for the old instant and re-plans it, never sending it (`TestI36_ADueDateMovedByAnyOtherPathIsNotRungAtItsOldTime`); a bare day written as a midnight timestamp stays a day alone when the unit's reminders are one, and a refused request corrected to an instant whose lead is ahead is armed at that lead (`TestI36_AMidnightTimestampKeepsADayOnlyReminderADay`, `TestI29_ARefusedRequestCorrectedAheadIsArmedAtItsLead`, `TestI36_ADayAloneThatAlreadyRangKeepsItsDayWhenCorrected`, `TestI36_ADayAloneCorrectedToANamedTimeIsATimedReminder`, `TestI36_TheLatestReminderSaysWhetherAMidnightIsADay`, `TestI36_ArmedRemindersSayWhetherAMidnightIsADayBeforeAnOlderOneThatFiresLater`, `TestI36_AUnitThatNeverHadAReminderReadsAMidnightAsATime`, `TestAskedDayOnly_ReadsTheFieldTheReminderIsAbout`); the reply to such a correction says when the asked reminder now rings, once, or, when it leaves none (the time past, every lead behind), that Nooma can no longer remind and why, never both (`TestI36_ACorrectionSaysWhenTheAskedReminderNowRings`, `TestI36_ACorrectionOfAnUnaskedTaskPromisesNoRing`, `TestI36_ACorrectionThatLeavesNoRingSaysSo`, `TestI36_AReminderThatAlreadyRangCanNoLongerRemind`, `TestI36_AnAskedEventOrADayLeftWithNoRingSaysSo`, `TestI36_ADayAloneWhoseReminderHourWentByNamesThatHourAllDay`, `TestI36_ADayAloneJustBeforeMidnightIsNotToldItNeverHadAReminder`, `TestSet_DayRingBehind_NamesTheHourTodaysReminderWas`, `TestDayReminderAt_IsTheConfiguredHourOnTheDaysOwnDate`, `TestRenderReply_ACorrectionThatLeavesNoRingSaysSo`, `TestRenderReply_ANoRingSentenceNeverSitsBesideAnotherAboutReminders`, `TestAskedRing_NothingLeftSaysWhy`, `TestI36_AMoveThatAlsoRemindsSaysWhenItRingsOnce`, `TestI36_ACorrectionOfAnAskedEventSaysEveryRingItNowHas`, `TestI36_AMoveThatSetsAnAskedEventsLeadsSaysItsRingsOnce`, `TestSet_RingsAt_SaysWhenAReminderRingsInEachLanguage`) | §5 step 4 |
| I30 | A correction is a patch: it changes only what it speaks about. A correction naming its referent is classified with that unit's current text, `event_at` and `due_at` in the prompt, so a time said alone comes back as the whole instant; and a correction whose only edit is new content that no longer states the date and anchored time the unit's body states for its `event_at`/`due_at` asks (`content_loses_date`) instead of writing, on both correction paths; a date equal to the unit's own is an echo that yields to such content when it keeps the instant and differs from the body, and otherwise stands as a same-date correction (`TestI30_ACorrectionIsAPatch`); one that changes the wording and the instant at once keeps both when the shown model's text states the new instant, on the explicit path only (`TestI30_ACorrectionOfTextAndTimeKeepsBoth`); one the unit already satisfies writes no `correction.applied` row nor signal and answers that nothing changed (`TestI30_ACorrectionThatChangesNothingSaysSo`); the unit's `title` follows its body in the same row, written when the model answered a fresh one for the unit it was shown, cleared when the body was rewritten or the date moved with none, and never taken from a model that was not shown the unit (`TestCorrectionRewritesTheTitle`, `TestCorrectionContentEditWithoutTitleClearsIt`, `TestCorrectionDateOnlyEditWithoutFreshTitleClearsIt`, `TestCorrectionDateOnlyEditWithFreshTitleTakesIt`, `TestChatPathCorrectionNeverTakesTheModelsTitle`) | §5 step 4 |
| I31 | A capture that cannot proceed (a classify call that fails, or an answer with no usable field or no type) fails in plain words with a stable class, persists no unit, and logs one line holding the class, provider and path but no secret and none of the captured text: `TestI31_AFailedCaptureNamesItsClassAndSavesNothing` (class, nothing saved), `TestCaptureHandler_FailuresAreStatusCodeAndMessageNotABare500` and `TestCaptureForms_ProviderFailuresAreSaidPlainly` (the log line, no leak) | §5.1 |
| I32 | A provider call has a deadline: a provider that never answers ends the capture as `provider_timeout` (504) with nothing saved, the CLI outwaits it, and a caller that hangs up is logged as `canceled`, never as unreachable: `TestBuiltProvidersTimeOutOnAHungServer`, `TestCaptureTimeoutOutlastsEveryProviderDeadline`, `TestHungProviderEndsInAPlainTimeoutThroughTheRealBinary` | §5.1 |
| I33 | A captured `event` arms one trigger per reminder lead still ahead — 24 h and 2 h before a timed event, the day before at 09:00 local for a date-only one — each with its own `capture.armed.trigger` row and `payload.lead_minutes`, and none at once when every lead is behind (`TestI33_EventRemindersAtTheLeads`); a lead nobody asked for that lands on the day the event is told, for an event on a later day, is not armed unless it is the last one left, by a capture, a correction or a re-arm on the capture day (`TestI33_NoUnaskedRingOnTheDayTheEventIsTold`, `TestI35_AReArmOnTheCaptureDayKeepsTheToldDayRule`, ADR-0037); on the told day no unasked reminder of an event on a later day rings at once, a lead the night pulled to now included, but on its own day at the reminder time, or quiet end, or not at all when only night is left (`TestI33_TheKeptRingIsNeverAtOnce`, ADR-0039); and on the told day no unasked reminder of an event that same day rings at once either: a lead behind is dropped, one ahead kept, and with none left nothing is armed, `capture.arm.refused` (`leads_behind`) and the reply names the instant read with no ring, while a correction expires what it no longer carries (`TestI33_NothingUnaskedRingsAtOnceOnTheToldDay`, `TestI33_AQuietHoursRefusalNamesWhatWasRead`, `TestArm_NothingUnaskedRingsAtOnceOnTheToldDay`, `TestArmAsked_AnUnaskedLeadIsNotPulledToNowOnTheToldDay`, ADR-0047) | §7 "Lead time" |
| I34 | An event reminder (a one-shot trigger) is never armed inside quiet hours: one whose lead falls there is armed at quiet end when that is before the event, else the evening before at the evening time, else at once when the arming instant is outside quiet hours, else not at all, which a capture records as a `capture.arm.refused` row (`quiet_hours`) (`TestI34_EventRemindersAreArmedAroundQuietHours`), quiet end and evening time being the user's stored preferences (`TestI34_EventRemindersFollowTheStoredNight`); a correction arms the same set, a lead pulled to now included, and expires a reminder left with no allowed instant for `quiet_hours` (`TestI29_CorrectedDateMovesTheReminder`); when due it is pushed whatever its `interrupt_level`, and one carrying a lead whose event has started is expired, never sent (`TestI34_EventRemindersArePushedAndNeverLate`); **except an asked reminder at a named time or armed at once** (ADR-0031), which neither the arm-time move nor the scan's `Defer` holds and whose lateness runs from its own `fire_at` (`TestArmAsked_NamedTimeInsideQuietHoursNotMoved`, `TestArmAsked_PastLeadInQuietHoursRingsAtOnce`, `TestVerdict_NightExemptOverdueFromFireAt`); the due scan defers to, and the digest waits for, the stored quiet end (`TestI34_TheScanWaitsForTheStoredQuietEnd`) | §7 "Lead time", "Delivery" |
| I35 | A change of the reminder preferences re-arms every armed one-shot reminder of every event still ahead through the decision a corrected date uses — a lead moved, added or dropped, a quiet-hours shift moved with its night — each recorded as a `config.reminder.*` row; an event already past, a recurring reminder and a non-event nobody asked about keep theirs; a reminder it creates takes the level of the event's earliest armed reminder (`TestI35_APreferenceChangeReArmsEventsAhead`, `TestI35_AQuietEndChangeMovesTheReminderItShifted`, `TestI35_ACreatedReminderTakesTheEarliestArmedLevel`); a save that changes nothing creates, moves or re-sends no reminder, even one whose evening-pulled lead already went out (`TestI35_ASaveThatChangesNothingTouchesNoReminder`), unless the last change's re-arm is pending, which it finishes (`TestI35_APendingReArmIsFinishedByTheNextSave`); and a reminder already sent is never sent again by a save, a change that does not touch its event, a change that moves the sent lead's slot and the save that finishes a pending re-arm included, while a send about another date covers nothing and a new later lead is armed (`TestI35_AReminderAlreadySentIsNeverSentAgain`, `TestI35_WhatWentOutIsTiedToItsLeadAndItsDate`); a lead pulled to the evening that fired and is still being delivered counts as sent (`TestI35_QuietPulledLeadInFlightCovers`, a regression guard for ADR-0032); a unit the user asked to be reminded of, of any type, is re-armed with them through the same decision, its asked reminder kept beside the leads, at the stored remind-me lead, a day alone moved by the date-only time and read from its armed rows (`TestI35_DateOnlyAtSaveMovesAskedDayOnly`, `TestI35_ASaveKeepsTheStoredRemindMeLead`, `TestI35_AnAskedEventKeepsItsAskedRingThroughASave`, `TestI35_ASaveThatDoesNotTouchAnAskedReminderMovesNothing`) | §7 "Lead time" |
| I36 | A reminder the user asked for (`remind_request: true`, never a word list) is armed at the time asked: a named time `remind_me_lead` before it (default 15 minutes, a vault preference), a day alone that day at the date-only time, the unit stored with `remind_me` and the row with `asked`, `day_only` and `night_exempt`; it is pushed once and becomes a check-in a bare answer closes or puts off (`TestI36_TheObservedCoffeeRequestRingsOnce`, `TestI36_APutOffAskedReminderIsAskedAgain`, `TestI36_ADayAloneRemindsThatDayAtTheDateOnlyHour`, `TestI36_TheLeadIsTheUsersPreference`); the delivery gate reads those keys from the row, so a named time rings through the night, once, armed ahead or at once (`TestI36_ANamedTimeRingsThroughTheNight`), and an asked named midnight passes at midnight (`TestI36_AnAskedNamedMidnightPassesAtMidnight`); `remind_request: false` arms nothing for a task (`TestI36_ARequestComesFromTheField`); an asked recurring reminder keeps its recurring row (`TestI36_AnAskedRepetitionKeepsRecurring`); the reply says when, in the message's language (`TestI36_TheReplyIsInTheMessagesLanguage`), or why nothing was set, with one `capture.arm.refused` row (`TestI36_AskedButNotArmedSaysWhy`) | §7 "Lead time" |
| I37 | A reminder never speaks of the past: one whose event is at or before now is not sent, by the push, by the digest or by Today. An armed one expires (`check.trigger.expired`, reason `passed`) and a fired one that never reached the user lapses (`Lapse`: `fired` to `expired`, `fired_at` kept, `check.trigger.lapsed`), each with a row; a recurring reminder's event is its occurrence read in the clock's zone, a recurring occurrence or a date-only event is past only from the next local midnight (`TestI37_DateOnlyEventIsCarriedOnItsDay`, `TestI37_BirthdayIsCarriedAfterNoonOnItsDay`), a reminder naming no event is never past, a row naming its event in the payload is compared with its unit's, and judged without the unit, reported once per unit, when it cannot be read (`TestI37_ModernFiredRowWithAPastAboutLapses`, `TestI37_ModernArmedRowWithAPastAboutExpires`, `TestI37_ACorruptUnitDoesNotStallAModernRow`), the report's expiries and lapses equal the rows written (`TestCheckEffectCompleteness_LapseAndExpireInOnePass`); the digest does not judge a recurring reminder late, holds a late or superseded one-shot row (neither sent nor lapsed), a moved row whose unit's new event also passed is retired as passed, an armed reminder keeps today's overdue verdict, a lapsed row covers no lead (`FiredForUnit`), Today counts after the gate and writes nothing, and a dry run reports the lapse and persists none (`TestI37_NilChannelTouchesNoRowAheadAndArmsNothing`, `TestI37_NoConversationOneLoudRow`, `TestI37_TodayListsArmedRemindersWithoutAChannel`, `TestI37_ClientsSevenRowsSendNothingPast`, `TestI37_ArmedOverdueKeepsTodaysVerdict`, `TestI37_ArmedRowWhoseEventPassedIsExpiredNotSent`, `TestI37_DigestSkipsHeldAndStaleOneShotRows`, `TestI37_LoneStaleFiredRowYieldsACatchUp`, `TestI37_TwoLapsedLeadsOnePassOneCatchUp`, `TestI37_ThreeMorePassesNoSecond`, `TestI37_CatchUpAfterUndeliveredLapseIsAttemptTwo`, `TestI37_ViableSiblingBlocksTheCatchUp`, `TestI37_SupersededInQuietHoursCatchUpAtQuietEnd`, `TestI37_QuietEndAfterEventIsRefused`, `TestI37_ACatchUpAnotherPassTookIsNotRecorded`, `TestI37_ANightEventWhoseLateReminderLapsesIsRefusedAndSaysSo`, `TestI37_ALiveReminderBlocksTheQuietHoursRefusal`, `TestI37_ACatchUpIdTakenByAMovedRowAdvancesTheAttempt`, `TestI37_ADateOnlyEventOnItsDayGetsACatchUp`, `TestI37_TodayToleratesAnUnreadableUnit`, `TestCheckEffectCompleteness_RefusedInTheNight`, `TestMoveReminderClearsCatchUpOnANewInstant`, `TestCatchUp`, `TestI37_StaleL24HealthyL2KeepsOneAtTheTwoHourLead`, `TestI37_ALateRowThatServedBothLeadsDoesNotCoverTheTwoHourLead`, `TestI37_APassThatCannotDeliverReplansNothing`, `TestI37_SupersededHeldWhenItCannotBeReplanned`, `TestI37_AStaleRowOfAMissingUnitIsRetired`, `TestI37_TheReplacementKeepsTheLevelOfTheRowItReplaces`, `TestI37_AnOverdueRecurringRowExpiresAndIsNeverReplanned`, `TestI37_AnUnreadableUnitHoldsItsStaleRowsAndIsReported`, `TestI37_SupersededRowReplansTheNewInstant`, `TestI37_AbortMidPassThenCleanPassCreatesNothingTwice`, `TestI37_DentistLapsedInDigestPathIsReplanned`, `TestI37_CanDeliverDefersOverdueArmedToTheStep`, `TestI37_DryRunEqualsTheRealScan`, `TestI37_ASupersededRowWhoseNewEventPassesIsRetiredAsPassed`, `TestI37_TodayHoldsSupersededAndLegacyRows`, `TestI37_ADryRunWritesNothingForAnUnreadableUnit`, `TestI37_AnArmedRecurringReminderDoesNotSupersedeALegacyRow`, `TestReminderVerdict_SupersededWhoseCurrentEventIsPastIsPassed`, `TestI37_LegacyRowSupersededByNewerArming`, `TestI37_BirthdayWaitingForTheDigestIsCarried`, `TestI37_LowEnergyHeldRowIsNotOverdue`, `TestReminderVerdict_SupersededAtSecondPrecision`, `TestReminderVerdict_SupersededOnlyFromEventAt`, `TestI37_PastBirthdayIsNeverSent`, `TestTodayCountsAfterTheGate`, `TestDryRunCountsALapseAndWritesNothing`, `TestReminderVerdict_RecurringOccurrenceInClockZone`, `TestReminderVerdict_ZeroLeadIsNotPassed`, `TestI37_FailedPushRetriedOncePerPass`, `TestI37_SurfaceFailureIsNotResentByTheProcess`, `TestI37_OutageWritesOneRowPerReminder`, `TestDueScanConcurrent_SurfaceConflictIsBenign`, `TestI37_DigestCarriesRecurringOnly`), a reminder says its unit's current text and instant, framed, one message per unit however many of its reminders came due together, a bare date without a clock time, and the armed text only when the unit cannot be read (`TestRenderUsesCurrentContentAndInstant`, `TestRenderUsesCurrentContentInTheDigest`, `TestRenderUsesTheUnitsInstantWhenThePayloadNamesNone`, `TestDigestSaysOneLinePerUnit`, `TestDateOnlyEventRendersWithoutATime`, `TestOneMessagePerUnitArmedSiblingUntouched`, `TestMissingUnitFallsBackToAction`, `TestPhraseSetsComplete`, `TestReminderOccasion_ShownInstant`), and says it in the user's language: a push in its unit's, the digest in the language the user usually writes in (ADR-0035, `TestTheDigestSpeaksTheLanguageUsuallyWritten`, `TestUsualLanguage`), English when none is known; the backfill takes the earliest `capture.classify` row by rowid and an empty language is NULL (`TestI37_SpanishUnitPushAndDigestInSpanish`, `TestPushFallsBackToLatestThenEnglish`, `TestFallbackSentencesSpeakTheLatestLanguage`, `TestProactiveSentences`, `TestRenderDigest_SpeaksTheSetItIsGiven`, `TestBackfillTakesTheEarliestClassifyByRowid`, `TestBackfillEmptyLanguageIsNull`, `TestLatestLanguageIncludesArchived`, `TestI26_TheCapturedUnitKeepsItsLanguage`); a timer's wording and Today follow the usual language (`TestTimerFollowsTheNewestUnitsLanguage`, `TestTodayRendersFromTheUnit`, `TestTodayFallsBackToEnglish`); a digest over 4096 UTF-16 units drops its last lines, says how many, leaves them undelivered for tomorrow and counts only the lines sent (`TestDigestOverTheMessageBoundDropsTheTail`, `TestDigestUnderTheBoundIsUnchanged`, `TestDryRunCountsOnlyWhatTheBoundKeeps`, `TestDigestBoundKeepsTheQuestion`) | §7 "Delivery", §5 |
| I39 | An open check-in does not stay open forever: one the user put off ("not yet", `capture.checkin.snoozed`) is asked again from the next calendar morning's digest, while its unit is still a live `task` or `mental_load` (re-checked at every re-ask), up to `max_checkin_reasks` times whether a re-ask is put off again or left unanswered, and the morning after the last closes it; one nobody answered, a nudge with no unit, an archived or superseded unit and any other kind (an `event` included) are never asked and close at the third morning; a closed one is `expired` with `surfaced_at` kept, logged `check.checkin.expired`, and no later answer reaches it, while an answer to a re-ask does and one racing the close is unmatched; the re-ask count is written with its restamp; a dry run asks and closes nothing; a missing `surfaced_at` decides nothing, and an unreadable unit skips only the re-ask, logged, while the lifetime still closes it (`TestI39_ASnoozedCheckinIsAskedTwiceThenCloses`, `TestI39_AnUnansweredCheckinClosesAndIsNeverAsked`, `TestI39_ASnoozedNudgeIsNeverAsked`, `TestI39_ASnoozedEventIsNotAsked`, `TestI39_AnAnswerToAReaskReachesIt`, `TestI39_AnExpiredRecurringCheckinLeavesTheNextOccurrence`, `TestCheckinStep_*`, `TestCheckIn_AnAnswerRacingTheDigestIsUnmatchedNotAFailure`, `TestDigest_ADryRunAsksAndClosesNothing`, `TestDigest_AReaskCountsEvenWhenItsRowFails`, `TestDigest_AnUnreadableUnitSkipsOnlyTheReask`, `TestDigest_AMissingUnitIsNoUnitNotAnUnreadableOne`, `TestDigest_TheNewestSnoozeDecidesTheFirstReask`, `TestDigest_TheSentRowCountsTheReasksLeftForLater`, `TestDigest_ASkippedReaskIsSaidOnceAMorningAndNeverByADryRun`, `TestDigest_ASkippedReaskIsSaidOnlyWhenOneWasDue`, `TestReaskDue`, `TestDigest_ANoTimeCheckinIsNeverDecided`, `TestDigestHistoryCoversTheCheckinLifetime`, `TestRenderDigest_AReaskSaysTheUnitWithoutItsInstant`, `TestRenderDigest_ReasksFollowTheDaysItems`, `TestAskAgainSentences`, `TestDigestBoundDropsReasksBeforeTheDaysItems`, `TestDigest_AtMostMaxReasksPerDigestOldestFirst`, `TestDigest_ReasksAreNotCountedAsCarriedReminders`, `TestDigest_ABareAnswerReachesTheLastItemShown`, `TestI39_ABareAnswerReachesTheLastThingThePassSent`); a digest asks at most `max_reasks_per_digest`, drops re-asks before day lines to fit one message, counts them apart from the carried reminders, and a bare answer reaches the last thing the pass sent | §5 step 1, §7 "Delivery" |
| I40 | A chat follow-up is read in its recent conversation (stored in the vault, the chat's last `conversation_context_turns` turns at any age, a push and the digest included, across a restart: `TestI40_TheChatIsItsLastTurnsAtAnyAge`, `TestI40_TheChatSurvivesARestart`, the newest turns' units lettered first `TestI40_TheNewestItemsAreLettered`, each turn at its local time `TestBuildPrompt_ATurnShowsWhenItWasSaid`, `TestConversationRepo_Contract`, the days-pass `task-done-from-chat`, its answer two hours after the digest) and corrects the item it follows, in the moment: a `correction` whose `referent` is a letter the prompt listed edits that unit through the explicit-referent path, stores no unit, and its pre-image's `referent.source` is `conversation`, and the answer names the instant it moved to (`TestI40_AFollowUpCorrectsTheItemItFollows`, `TestRenderReply_AMovedCorrectionNamesWhereTo`, the days-pass `follow-up-moves-meeting`); a follow-up's `reminder_leads_minutes` becomes the event's own leads, its reminders re-planned at them and named in the answer (`TestI40_AFollowUpReplacesTheEventsLeads`, `TestRenderReply_ALeadsCorrectionNamesTheReminders`, the days-pass `dentist-lead`), kept when the event moves, the preferences change or the due scan re-plans (`TestI40_AnEventsOwnLeadsFollowItsNewTime`, `TestI35_APreferenceChangeKeepsAnEventsOwnLeads`, `TestI37_AReplanKeepsAnEventsOwnLeads`), and leads that cannot apply write nothing and are never answered as set (`TestI40_LeadsThatCannotApplyChangeNothing`); a letter that was not listed never binds, and a unit no longer live is never lettered (`TestI40_ALetterThatWasNotShownNeverBinds`, `TestReadFollowUp`, `TestI40_AUnitNoLongerLiveIsNeverALetter`); `unclear` with the model's question asks it and stores nothing, with one `correction.ambiguous` row, reason `referent_unclear` (`TestI40_AnUnclearFollowUpAsksInTheMoment`), and an answer naming none of the items is `chitchat` and changes nothing (`TestI40_AnAnswerNamingNoItemChangesNothing`); a bound remind-me makes its item an asked reminder and stores nothing, its leads never armed twice, and an undated or too-late one says no reminder was set and why (`TestI40_ARemindMeFollowUpRemindsTheItemItFollows`, `TestI40_ARemindMeOfAnEventAddsOnlyTheAskedReminder`, `TestI40_ARemindMeOfAnUndatedItemSaysNoReminderWasSet`, `TestI40_ARemindMeTooLateForItsLeadSaysWhy`), and one that names a new instant moves the item first and names the move and every ring (`TestI40_ARemindMeThatMovesTheItemMovesItThenReminds`, `TestI40_ARemindMeThatMovesTheItemTooLateSaysWhy`, `TestMovesDate`), and a bare date restating the item's own day moves nothing (`TestI40_ARemindMeRestatingTheItemsDayDoesNotMoveIt`, `TestI40_ARemindMeNamesTheItemInTheUsersZone`); a remind-me of a recurring reminder arms and refuses nothing and names its rule and next occurrence, a one-off whose time passed is still refused, and a move of a recurring reminder, asked or not, re-anchors its one trigger by its rule (`TestI40_ARemindMeOfARecurringReminderSaysItAlreadyDoes`, `TestI40_ARemindMeOfAOneOffWhoseTimePassedStillSaysSo`, `TestI40_AMoveOfARecurringReminderReanchorsIt`, `TestFollowAsked_ARecurringReminderStaysRecurring`, `TestSet_AlreadyEvery`; the next ring as the due scan rings it, `TestNextRing_IsWhenTheDueScanRingsIt`), and leads beside a stray `remind_request` are set as leads, nothing asked (`TestI40_LeadsWinOverAStrayRemindRequest`, leads binding whatever the type `TestI40_LeadsBindWhateverTheType`); a bound follow-up answers no relation question, whatever outcome its reading carries (`TestI40_ABoundFollowUpAnswersNoRelationQuestion`); a referent beside any other type is ignored (`TestI40_ANewMessageStaysNew`); a message with no chat is read alone (`TestI40_AMessageWithNoChatIsReadAlone`); the exchange, a push and the digest are turns about the units they named (`TestCaptureHandler_RecordsTheExchange`, `TestDeliver_APushIsATurnOfTheChat`, `TestDigest_IsATurnAboutTheUnitsItNamed`) | §5 step 1, step 4 |
| I41 | The morning digest names every live `task` due that local day, nobody asked to be reminded of, as its unit's line, leading the digest, and still sends a digest with nothing else to say (`TestI41_TheDigestNamesATaskOnItsDueDay`, the days-pass `task-done-from-chat`, its answer two hours after the digest); one still live after its day is named for `due_task_digest_days` mornings in all and then no more (`TestI41_AnOverdueTaskIsNamedForDueTaskDigestDaysMornings`); once a day, never on a dry run (`TestI41_ADueTaskIsNamedOnceADay`, `TestI41_ADryRunNamesNothing`); the care gate never holds one and it takes none of a low-energy digest's slots (`TestDigest_LowEnergyNeverHoldsADueTask`); its capture reply names its day and that morning's digest when the day is after the capture's, and is `Listo, anotado.` otherwise (`TestI41_ADatedTaskIsAnsweredWithItsDayAndTheDigest`, `TestI36_ARequestComesFromTheField`) | §7 |
| I42 | A chat follow-up that says a listed task is done, or a listed event already happened, closes it (ADR-0040, ADR-0046): a `task_checkin_outcome: done` whose `referent` is a listed letter binds that unit, whatever the type, and a `task` or `event` still `pool` with no recurring reminder moves `pool → archived`, its armed reminders expired, its open check-ins answered `engaged`, one `capture.task.closed` (or `capture.event.closed`) row with the status before and after, no unit stored, and the reply naming it; no later digest names it (`TestI42_ADoneFollowUpClosesTheTaskItFollows`, `TestI42_ADoneDropsTheTasksRemindersAndAnswersItsCheckIn`, `TestI42_ADoneFollowUpClosesTheEventItFollows`, `TestI42_ADoneAnswersTheEventsCheckIn`, `TestI43_ACheckInAnswerClosesThePushedItemItNames`, `TestReadFollowUp`, `TestDoneCloses`, `TestRenderReply_AClosedTaskIsNamed`, the days-pass `task-done-from-chat`); `unclear` with the model's question asks and closes nothing (`TestI42_AnUnclearDoneAsksWhichAndClosesNothing`); a not-yet changes nothing (`TestI42_NotYetChangesNothing`); a recurring series is not ended (`TestI42_ARecurringTaskIsNotEnded`, `TestI42_ARecurringEventIsNotEnded`); a done that closed nothing, in a chat or read alone, says so (`TestI42_ADoneThatClosesNothingSaysSo`, `TestI42_ADoneReadAloneClosesNothingAndSaysSo`), while one from the UI or the API keeps the chitchat's reply (`TestI42_ADoneOutsideAChatIsNoChatAnswer`); beside a chat the prompt says a done names its item, a task finished or an event that took place, and the prompt with none is unchanged (`TestBuildPrompt_ADoneNamesItsItem`, `TestBuildPrompt_NoChatCarriesNoFollowUpMachinery`) | §5 step 1, step 4 |
| I43 | Beside a chat, an answer names the item it is about (ADR-0044): a `remind_request: true` with a listed `referent` binds that item whatever the reading's type (`TestReadFollowUp`, `TestI43_ARemindMeAfterAPushRemindsTheItemItFollows`), and leaves the push's check-in open; a closing check-in outcome closes only the open check-in of the item its `referent` names, never the newest one by default (`TestI43_ACheckInAnswerClosesThePushedItemItNames`), and one naming no item, or an item with no open check-in, closes nothing and is recorded unmatched (`TestI43_ACheckInAnswerNamingNoItemClosesNoCheckIn`, `TestI43_AnAnswerNamingAnItemWithNoCheckInClosesNone`); a snooze naming a shown item puts off that item's check-in, or none when it has none, and one naming no item the newest (`TestI43_ASnoozeNamingAPushedItemPutsOffItsCheckIn`, `TestI43_ASnoozeNamingAnItemWithNoCheckInPutsOffNone`, `TestI43_ASnoozeNamingNoItemPutsOffTheNewest`); read alone, the newest open check-in, as before (`TestCheckIn_TheMostRecentIsChosenAndTheChoiceIsRecorded`); a remind-me's answer names every ring the item has (`TestI40_ARemindMeOfAnEventAddsOnlyTheAskedReminder`, `TestI40_ARemindMeThatMovesTheItemMovesItThenReminds`); beside a chat the prompt says what Nooma asked is a pushed turn whose item an answer names, that a message answers the latest exchange, and that a bare remind-me names the item it follows, and the prompt with none is unchanged (`TestBuildPrompt_ACheckInAnswerNamesThePushedItem`, `TestBuildPrompt_NoChatCarriesNoFollowUpMachinery`) | §5 step 1, step 4 |
| I44 | Beside a chat, a message names its own leads (ADR-0045): a capture whose event has a time of day and whose `reminder_leads_minutes` a preference may hold stores them as the unit's `reminder_leads`, arms exactly those rings, is not asked whatever its `remind_request`, and is answered with them as said (`TestI44_ACaptureArmsTheLeadsItsMessageNames`, `TestRenderReply_ACaptureNamesTheLeadsItWasGiven`, `TestSet_NamedLeads`); one already behind rings on the event's day, named as when it rings (`TestI44_ANamedLeadAlreadyBehindRingsOnTheEventsDay`), a chat's first message reads them too (`TestI44_AFirstMessageArmsTheLeadsItNames`), and stray leads arm nothing for an unasked task (`TestI44_StrayLeadsArmNothingForAnUnaskedTask`), and leads that cannot apply leave the capture as it was (`TestI44_LeadsACaptureCannotApplyChangeNothing`); a follow-up with `reminder_leads_add` joins its leads to the item's own, else to the leads its armed reminders serve (`TestI44_AnAddedLeadKeepsTheItemsReminders`, `TestAddEventLeads`, `TestDecode_ReminderLeadsAdd`), an asked ring kept asked beside them (`TestI44_AnAddedLeadKeepsTheAskedRingAsked`); an own lead never rings at once on the told day (`TestArm_AnEventsOwnLeadsNeverRingAtOnceOnTheToldDay`, `TestFollow_OwnLeadsAllBehindWithNothingLiveRingOnTheEventsDay`); every prompt reads the leads, beside a chat for a listed item too, and a done that could be about several listed items asks which (`TestBuildPrompt_AMessageAsksForItsOwnLeads`, `TestBuildPrompt_ADoneNamesItsItem`) | §5 step 1, step 4; §7 |
| I45 | A chat recall answers within the scope its reading carries (ADR-0048): a window alone lists the live units whose instant falls in it, by that instant, up to `recall_window_limit` — what was told on a day, or what is ahead from now, nothing already past (`TestI45_ATimeWindowListsWhatWasToldThen`, `TestI45_WhatTheUserHasIsWhatIsAhead`); terms the model wrote narrow the answer to what a term names lexically among what the vector admitted, a synonym included, the code expanding no word (`TestI45_ATermAnswersWithWhatNamesIt`, `TestI45_ASynonymTheModelWroteFindsTheUnit`), a window narrowing terms further (`TestI45_TermsAndAWindowNarrowTogether`), and terms nothing names leave the unscoped answer (`TestI45_TermsNothingNamesFallBackToTheFloor`, `TestPrecise`); the store lists a window by `UnitRepo.LiveInWindow`, both repositories under one contract | §5 |
| I46 | Timers are listed and cancelled from chat through the list the code shows (ADR-0051): every prompt carries the live timers, numbered by `fire_at` then id up to `MaxReminderChoices`, or says none is set (`TestBuildPrompt_ReadsWhatAMessageAsksOfTheTimers`, `TestRenderTimerList`); a `timer_request: list` answers with those timers whatever the reading's type (except on a correction that names its unit, which corrects it and touches no timer: `TestI46_ACorrectionNamingItsUnitIsNoTimerRequest`), stores nothing and says so when there are none (`TestI46_AListNamesTheLiveTimers`, `TestI46_AListWithNoTimerSaysNoneIsSet`, `TestI46_AListPastTheShownOnesSaysHowManyMore`); a `cancel` naming a listed position moves that timer `pending → cancelled`, never deletes it, and writes one `capture.timer.cancelled` row (`TestI46_ACancelCancelsTheListedTimerItNames`); one naming no listed position asks which, with the list, and cancels nothing (`TestI46_AnUnclearCancelAsksWhichAndCancelsNothing`); one with no live timer says none is set, and one whose timer rang meanwhile says it is no longer set (`TestI46_ACancelWithNoTimerSaysNoneIsSet`, `TestI46_ACancelOfATimerNoLongerPendingSaysSo`); `TimerRepo.Pending` lists every pending timer, both repositories under one contract; `/ui/timers` lists the same live timers, soonest first, writing nothing (`TestI46_TheTimersPageListsTheLiveTimers`, `TestI46_TheTimersPageSaysWhenNoneIsSet`), and its cancel is the chat's transition, one `capture.timer.cancelled` row with its position and surface `ui`, no signal, no unit (`TestI46_ACancelFromTheUIIsTheChatsTransition`, `TestI46_AChatCancelNamesItsSurface`); a timer no longer set logs nothing (`TestI46_AUICancelOfATimerNoLongerSetSaysSoAndLogsNothing`) | §8 |
| I47 | Every verdict the user gives emits its learning signal on every surface it can be given from (doc 02 §9's table, ADR-0052): a graph delete or confirm and a chat "no" or "yes" to a relation question emit `relation_reject` / `relation_confirm` typed by the relation's `relation_type`, with its `created_by` and the `confidence` the user judged in the context (`TestI47_AGraphDeleteSignalsTheRelationsTypeAndMaker`, `TestI47_AGraphConfirmSignalsTheRelationsTypeAndMaker`, `TestI47_AChatRejectSignalsTheRelationsTypeAndMaker`, `TestI47_AChatConfirmSignalsTheRelationsTypeAndMaker`), and a relation already gone emits nothing (`TestRejectRelation_ARelationAlreadyGoneEmitsNothing`); a check-in answered done, or drop, emits `nudge_engaged` (positive) or `nudge_declined` (negative), and so does a done follow-up that answers it (`TestI47_ACheckInAnsweredDoneSignalsEngaged`, `TestI47_ACheckInAnsweredDropSignalsDeclined`, `TestI47_ADoneFollowUpSignalsEngagedForTheCheckInItAnswers`); a snooze emits a neutral `nudge_ack` (`TestI47_ASnoozedCheckInSignalsANeutralAck`); one that closes unanswered emits `nudge_ignored`, after the ack when it was put off, and a dry run emits nothing (`TestI47_ACheckInNobodyAnsweredSignalsIgnored`, `TestI47_ASnoozedCheckInThatClosesSignalsAckThenIgnored`, `TestI47_ADryRunSignalsNothing`); a timer cancel emits nothing (`TestI47_ATimerCancelSignalsNothing`); a nudge signal is written after its decision_log row, so a failing signal store still leaves the row of a check-in answered, closed unanswered or answered by a done follow-up (`TestI47_ACheckInAnswerIsLoggedBeforeItsSignal`, `TestI47_AnUnansweredCloseIsLoggedBeforeItsSignal`, `TestI47_ADoneFollowUpIsLoggedBeforeItsSignal`); the correction, belief and state signals are pinned on their own paths (`TestCorrection_*` in `internal/brain`, `belief_edit_test.go`, `belief_retire_test.go`, `checkin_test.go`); migration 0013 types the pre-M5 graph deletions from their `relation.rejected` rows and the confirms from their live relations, adds no row and leaves a chat deletion untyped (`TestBackfillTypesAGraphDeleteFromItsDecisionRow`, `TestBackfillTypesAConfirmFromItsLiveRelation`, `TestBackfillLeavesAChatRejectUntyped`, `TestBackfillKeepsATypedSignal`), leaves a row naming no type untyped, takes the first row of a retried delete, keeps a typed confirm and types no confirm from a rejected row (`TestBackfillLeavesARowWithNoPreviousTypeUntyped`, `TestBackfillTakesTheFirstRowOfARetriedDelete`, `TestBackfillKeepsATypedConfirm`, `TestBackfillTypesNoConfirmFromARejectedRow`) | §9 |
| I48 | The nightly `learn` slot moves a relation type's bar by doc 02 §9's rule and says why (ADR-0053, M5's demo): six same_topic links rejected and two confirmed, from the graph and the chat, raise the bar 0.30/0.50 → 0.35/0.50 with exactly one `consolidate.learn.relation_threshold` row at the pass's instant, saying "6 of the last 8" and carrying the counts and the eight signal ids; the same night again and a night past the cooldown change nothing; a same_topic link judged at 0.33 the next night is not stored (`TestI48_SixSameTopicRejectionsRaiseTheThreshold`, and through the compiled binary `TestM5Demo_TheCompiledLearnPassRaisesTheBar`); a night that moves nothing writes nothing, and a pinned type is never written (`TestI48_ANightThatLearnsNothingWritesNothing`, `TestI48_APinnedTypeIsNeverWritten`); the rule itself (`TestStepRelation_*` in `internal/core/learning`), and the store's write refusing a pin, under one contract (`RunLearnedThresholds`) | §9 |
| I49 | A relation below its type's current persist bar is dormant, decided at read time by `relation.Dormant` (doc 02 §4): when the learn pass's bar for same_topic rises from 0.30 to 0.35, a 0.33 relation leaves the graph (a chord between two awake neighbours included), its unit's page and Today's question, while its row stays stored and unchanged, and with the bar back at 0.30 it shows again (`TestI49_ARelationBelowItsTypesBarIsDormantAndComesBack`); the digest does not ask about it and leaves its question queued (`TestI49_TheDigestDoesNotAskAboutADormantRelation`); it cannot be confirmed or rejected (`TestI49_ADormantRelationIsNotCurated`); it feeds no focus adjacency (`TestToday_ADormantRelationLiftsNothing`); a question asked before its relation went dormant is still answered in the chat (`TestI49_AQuestionAskedBeforeItsRelationWentDormantIsStillAnswered`); the queue's read carries each relation's confidence (`RunPendingQuestionRepo`'s confidence case); the boundary agrees with `Decide` and a NaN is awake (`TestDormant_*`) | §4 |
| I50 | A goal check-in is answered by naming it (ADR-0054, doc 02 §7): beside a chat the prompt lists every open goal check-in by position and nothing else about the goal, and with none, or read alone, the prompt is unchanged (`TestI50_TheChatPromptListsTheOpenGoalCheckIn`, `TestBuildPrompt_ListsTheOpenGoalCheckIns`, `TestBuildPrompt_NoOpenGoalCheckInNoGoalMachinery`); `goal_target` with `goal_outcome` engaged or declined closes it with its row and `nudge_engaged`/`nudge_declined`, snooze leaves it open with `nudge_ack`, even messages after the question (`TestI50_AGoalAnswerClosesItsCheckIn`); a goal answer is the message's only check-in answer (`TestI50_AGoalAnswerIsTheMessagesOnlyCheckInAnswer`); a nudge answer never closes a goal check-in (`TestI50_ANudgeAnswerNeverClosesAGoal`), nor does a message read alone (`TestI50_ReadAloneAGoalIsNotListed`), a position not listed or unclear (`TestI50_APositionNotListedClosesNothing`, `TestReadGoalAnswer`), or a correction, which lands on the unit it names (`TestI50_ACorrectionNeverLandsOnAGoal`); the goal answer phrasings (`classify-goal-*`) are read against `goal_target`/`goal_outcome`, strictly (`TestCheckGoalFieldsAreStrict`) | §7 |
| I51 | A stagnant goal is asked at its cadence (doc 02 §7, ADR-0054): `pattern_eval` arms a `pattern_based` check-in carrying the goal's `belief_id`, with its instant, and one row; the morning digest asks it as its own item, the exact text "¿Seguís con «…»?" in the user's language with no lateness note, never pushed alone (not in quiet hours, not after the day's digest went out), held on a low-energy morning, previewed by Today (`TestI51_TheGoalIsAskedInTheDigestNeverAlone`, `TestI51_ALowEnergyMorningHoldsTheGoal`); unanswered it closes at the third digest as ignored and the goal is asked again after the plain interval (`TestI51_AnIgnoredGoalIsAskedAgainAtItsInterval`); a goal answer closes it and its signal names the belief; no new check-in before `goal_stagnation_days`, one at exactly that, and after a declined answer only at twice it (`TestI51_AStagnantGoalIsAskedAndAnsweredAtItsCadence`, `TestI51_AnArmedGoalCheckInHasAnInstant`, `TestGoalCheckInsDue`); a night that asks no goal writes nothing (`TestI51_ANightThatAsksNoGoalWritesNothing`); both stores read each goal's latest check-in alike (`RunTriggerDelivery`'s `GoalCheckIns` case) | §7 |
| I52 | The nightly `learn` slot moves `goal_stagnation_days` by doc 02 §9's goal cadence rule (ADR-0055): five goal check-ins ignored lengthen it 21 → 28 with one `consolidate.learn.goal_cadence` row at the pass's instant ("5 of the last 5") and the calibration stamp, and re-running, the same night or past the new interval, changes nothing (`TestI52_FiveIgnoredGoalCheckInsLengthenTheInterval`); three engaged shorten it to 14 (`TestI52_ThreeEngagedShortenIt`); an Admin save pins it and the learner never writes it, the store refusing too (`TestI52_AnAdminSavedIntervalIsNeverWritten`, `TestLearnGoalCadence_APinIsNeitherWrittenNorRecorded`, `RunConfigSetters`); a nudge about no goal and a snooze are no evidence (`TestI52_OnlyGoalCheckInsAreEvidence`, `RunSignalRepo`'s `GoalVerdicts` case); after a decline a goal waits twice the learned interval (`TestI52_TheDeclineFactorFollowsTheLearnedInterval`); the rule itself (`TestStepGoalCadence_*`) | §9 |
| I53 | The summary of what was learned (doc 02 §9, ADR-0056): a learned relation bar reads as one sentence built from its decision row ("raised … from 0.30 … 6 of the last 8"), undoable; an undo restores 0.30/0.50 and pins it with one `learning.undone` row, and six fresh rejections a week later move nothing; a release unpins it with one `learning.released` row, and the evidence before it never moves it; no signal or row is deleted (`TestI53_AnUndoneRelationBarIsPinnedAndAReleaseResetsItsEvidence`); the same for the goal cadence, 28 undone to 21 and released (`TestI53_AnUndoneGoalCadenceIsPinnedAndAReleaseResetsItsEvidence`); nothing to undo or release refuses and writes nothing (`TestI53_NothingToUndoOrReleaseWritesNothing`), and so does an undo of a value moved or pinned since the learner's change (`TestI53_UndoRefusesAValueMovedOrPinnedSinceTheLearnersChange`); an Admin save of the goal days is the sentence, and the learner's older change is no longer undoable, released or not (`TestI53_AnAdminSaveIsTheNewestWordOnTheGoalCadence`); an undo restores a surface bar the raise lifted (`TestI53_AnUndoRestoresTheSurfaceBarTheLearnerLifted`); rows of one second are read in write order (`TestI53_InOneSecondTheLaterRowIsTheNewest`); both stores pin and release alike (`RunLearnedThresholds`, `RunConfigSetters`) | §9 |
| I54 | A bundle round-trips (ADR-0057). Export half: `nooma export` writes exactly `nooma.db` (a sound snapshot at the schema the manifest states), `nooma.yml` byte for byte and the attachments, each listed with its size and sha256, which re-reading the zip confirms, and never `.env`, `derived/`, `logs/` or the lock (`TestI54_AnExportRoundTripsAtTheFileLevel`, `TestWrite_ThenVerify_RoundTripsEveryFile`); a bundle disagreeing with its manifest or unsafe to unpack is refused (`TestVerify_RefusesABundleThatDoesNotMatchItsManifest`), and so is a hostile one: a name twice, a link or directory, names differing only by case (Greek final sigma included), Windows-reserved names (the full device list: `COM¹`, `LPT0`, `CON .txt`, `CONOUT$`), an oversized manifest, an entry larger than declared, a bomb whose zip header lies (`TestVerify_RefusesAHostileBundle`, `TestVerify_StopsABombWhoseZipHeaderLies`, `TestWrite_RefusesAWindowsReservedName`); a failed export leaves no file, and an endpoint with credentials or a query string, an unknown key and a second YAML document are each refused (`TestExport_RefusesAndLeavesNoFile`, `TestExport_AVerifyFailureLeavesNoFile`, `TestDecodeRejectsASecondDocument`). Import half: export then import gives the same units (archived included), relations, vectors under each model and attachments, a rebuilt word index, `nooma.yml` byte for byte but Telegram off, and no `.env` (`TestI54_AnExportImportsBackToTheSameBrain`); an older bundle migrates forward (`TestImport_MigratesAnOlderBundleForward`); a target not empty, a newer format or schema, too little space, an unsound database or a manifest disagreeing with it are refused leaving no vault (`TestImport_RefusesAndLeavesNoVault`); unknown free space warns and continues (`TestImport_WarnsAndContinuesWhenFreeSpaceIsUnknown`), free space exactly the declared size is refused and the margin is enough (`TestImport_KeepsItsFreeSpaceMargin`), measured before anything is created (`TestImport_ChecksFreeSpaceBeforeCreatingAnything`), and a failed last move puts the empty target back (`TestImport_RestoresTheEmptyTargetWhenTheLastMoveFails`); the edit keeps every other byte (`TestDisableTelegram_TurnsItOffChangingNothingElse`), and what it produced is decoded strictly, a rewrite included (`TestDisableTelegram_RewritesWhenTheValueCannotBeLocated`, `TestDisableTelegram_RefusesAnEditThatDoesNotDecode`, `TestDisableTelegram_ATaggedValueTakesTheRewrite`) | doc 03 |
| I55 | `nooma doctor` never writes the vault's database file: it opens it read-only (ADR-0059), though SQLite may create the `nooma.db-wal` and `nooma.db-shm` sidecars when missing, owned by whoever runs it (so on a server it runs inside the container, docs/08); so a vault behind the binary stays at its version, the file is byte for byte what it was, and the report says serve will migrate it (`TestI55_DoctorWritesNothingAndLeavesTheSchemaWhereItWas`); a read-only vault never migrates and refuses a write (`TestOpenReadOnly_NeverMigratesAndCannotWrite`); a vault ahead of the binary fails naming the upgrade (`TestCheckSchema_AheadOfTheBinaryFailsNamingTheUpgrade`); `nooma status` reads the version the same way and leaves it (`TestStatus_LeavesAnOlderVaultsSchemaWhereItWas`) | §5 |
| I58 | A Telegram voice note is read as typed text (doc 02 §5, ADR-0062): a stranger's is never fetched; an allowed one is downloaded, transcribed in memory and admitted as its trimmed transcript marked as voice, leaving no file behind; with `audio_transcription` unbound, past `telegram.MaxVoiceSeconds`, or unheard (an error, an empty transcript, a download past `telegram.MaxVoiceBytes`) it is answered in the sender's language and nothing is captured; the reply is the typed reply, prefixed with what was heard only for an out-of-scope request, an ask and a which-timer question, in both languages (ADR-0066: a chitchat is not echoed); and a voice capture writes one `capture.voice.transcribed` row (`TestI58_*`) |
| I59 | A reply that carries a fact is built by code (doc 02 §5 step 2, ADR-0064): the recall answer (one item ahead, past, due, undated; several; none) is the exact pinned sentence in both languages, a day counted in now's zone and said as a person says it, a time with no leading zero; and a recall over a vault calls the provider for `capture_processing` and `relation_evaluation` alone, with the classification answered, never a wording task; a reminder push is the exact pinned sentence (`Acordate: turno con el oculista, hoy a las 11:00.`), a unit with an instant and no title is never said by its content or an ISO date on any of the recall (an event or a due day), push, digest and Today surfaces (`Acordate: tenés algo anotado hoy a las 22:30.`, ADR-0065, `TestI59_UntitledDatedUnitIsNeverSaidByItsContent`, `TestI59_UntitledDatedUnitIsNotSaidByItsContentInTheDigestAndToday` for the reminder lines of the digest and of Today, `TestI59_UntitledDatedUnitWithNoComputedInstantSaysItsOwnDate` for a push that computes no instant, `TestI59_UntitledRecurringUnit*` for the recurring shapes), a ringing timer is `Es la hora: sacar la ropa.` on time or late, the morning digest is the exact pinned message (`Buen día. Tenés 2 cosas:` with each line's day, a task due as `para hoy` or `era para ayer`, the question after `Una pregunta más:`, `Y 2 más que te cuento mañana.` over the bound), a capture confirmation is the exact pinned sentence (`Listo, anotado para el jueves 12 de noviembre a las 10:00. Te aviso el día anterior y unas horas antes.`; `Listo, te aviso mañana a las 0:20.` for a timer; `Lo anoté, pero no te puse aviso: esa hora ya pasó.`), a correction is `Listo, lo pasé para mañana a las 11:00. …`, `Listo, lo corregí.` or `Ya decía eso, así que no cambié nada.`, the timers' list writes each hour as `Clock` does (`TestI59_ConfirmationIsBuiltByCode`, `TestI59_CorrectionIsBuiltByCode`, `TestI59_TimersListNamesEachClockAsCodeSaysIt`), and a check pass that pushes, rings or digests calls no provider task at all (`TestI59_*`). Grown one surface per link of warm-replies |
| I60 | A dated unit is named (doc 02 §5, ADR-0065): a capture with its own instant whose title was dropped asks the model once for it, with the `unit_title` task, before its reminder is armed, which then says it; an undated unit and a usable title ask nothing; a provider error or an unusable answer leaves the title `NULL` and the capture whole; a title written meanwhile survives and logs nothing; a correction that clears the title of a dated unit names it against the new body; every write is a `capture.title.named` or `correction.title.named` row with `previous` null (`TestI60_*`, `NameIfUntitled` in the repo contract); the night's `title` phase names at most `title_backfill_per_pass` units, a pending reminder first, then ahead, then past, writes only the title (content, instants and status untouched, a titled unit never asked), logs `consolidate.title.named` with `previous` null and `consolidate.title.unnamed` with a reason, goes on past a provider error or a failed title write, rewrites the reminders under `consolidate.title.reminder_retexted` (exactly the rows `consolidate.title.named` then that, never a `correction.reminder.moved`; the same split on a correction that names, `correction.title.reminder_retexted`), and with no provider writes nothing (`TestI60_Night*`, `SelectToName` and `UntitledDated` in the repo contract) | §5 step 1, step 4, §6 item 8 |

Four of these are better verified with a structural test than a behavioral one:

- **I01** — a test that fails if the literal `"focus"` appears as a status value in the tree.
- **I03** — a test that fails if a `DELETE FROM units` or a `DELETE FROM self_beliefs` appears outside the migrations.
- **I13** — a test verifying the migration declares no FK on `learning_signals.target_id`.
- **I23** — a `go/ast` test asserting `applyWithPreImage` is the only function that reaches any
  `UnitRepo.Update*` method, and that `recordPreImage` precedes `dispatchEdits` in its statement
  order. A behavioral test proves the ordering holds on the paths it exercises; this one proves no
  other path exists. It also refuses to pass vacuously — it fails if it scans no files, if
  `applyWithPreImage` is absent, or if either call is missing — and refuses to guess, failing
  loudly when the two calls sit in one statement or inside a closure where their order cannot be
  read.

They are ugly tests and they are worth gold: they are exactly the invariants somebody will
break without noticing eight months from now, with the best intentions.

**Maintenance rule**: if a conformance test fails, there are two legitimate exits — fix the
code, or change doc 02 **and** the corresponding ADR in the same PR. Weakening the test so it
passes is not one of the two.

**A second, narrower class lives in the same package, deliberately not given an `I##` number**:
an ADR-anchored structural gate, proving a shape a specific `Accepted` ADR requires rather than a
doc-02 invariant. `test/conformance/httpapi_secret_compare_test.go` is the first of these —
`requireCookie`'s and `requireToken`'s (ADR-0007, ADR-0028) own handler bodies must match a
literal, declared template exactly, statement by statement, which is what pins the
`crypto/subtle.ConstantTimeCompare` comparison in place; separately, the decode step must have no
signature through which an early-return-on-error could be written — proven on the AST, the same
maintenance rule applying: fix the code, or supersede the ADR in the same PR. Any change to either
handler's shape, refactor or otherwise, means updating the matching template in the same commit.
It resolves `requireCookie`, `requireToken` and `presentedSecret` by name, so it also fails
loudly — naming both files — the moment a second top-level declaration of any of those three
names appears anywhere else in the package, including one a build tag excludes from the real
build: `go/parser` parses it regardless, and until that guard existed it silently won or lost the
name lookup with no signal either way.

A sibling gate, `test/conformance/httpapi_ui_wiring_test.go`, checks the wiring
`httpapi_secret_compare_test.go` does not: that `newUIMux`'s two guarded leaves (`GET /ui`,
`GET /ui/{$}`) are each wrapped in exactly `requireCookie(d.Token)`, and that its open leaves
(the three `/ui/static/*` assets) are not wrapped at all — an expected-wiring table matched
against the AST, so swapping in a different guard function, leaving a guarded leaf unwrapped, or
wrapping an open one, all fail with expected-vs-found. Scoped to the UI subtree: the API side's
`apiRoutes` is guarded once, for the whole `guardedMux`, by the single
`requireToken(d.Token)(guardedMux)` wrap in `Handler` — there is no per-route wiring for a route
in `apiRoutes` to omit, so the same per-leaf check does not apply there.

---

## 5. Golden sets and fixtures

Three data artifacts built **before** the code that consumes them:

### `testdata/recall/` — the recall golden set (ADR-0010)

A small corpus of units with realistic content, a set of queries, and the expected order of
the fused result. It is the regression detector for recall quality: without it, "recall got
worse" is a feeling; with it, it is a test that fails with a diff.

It feeds all three consumers of hybrid recall: answering a `recall`, finding dedup candidates
during capture, and finding pairs during the `connect` phase.

### `testdata/classify/` — the JSON gate corpus (ADR-0002)

Input messages with their expected structured output, covering the complete taxonomy of doc 02
§5 and the orthogonal resolution fields. **Written once, used in two places**: the capture
pipeline tests, and the `nooma doctor` provider quality gate. Sharing the corpus is
deliberate — what we test is what we ask the user to validate on their machine.

It must include deliberately broken cases: truncated JSON, a field with the wrong type, an
unknown enum. Those are the ones that prove I14. It must also include at least one otherwise
well-formed response wrapped in a markdown code fence — doc 02 §5.1's preamble-tolerance rule,
confirmed against a live OpenAI key — since a fence is not one of I14's three malformed shapes: a
fenced-but-clean object must decode with **zero** degradations, not a recorded one.

### `testdata/llm/` — recorded responses

Real responses from each provider, recorded once and replayed by a fake provider. They allow
testing the full pipeline without network and without cost.

**The reminder phrasing set** (`testdata/llm/reminders/`, ADR-0033) is the one set made on
purpose for one prompt. A phrasing is authored with `record: true` and the reading it should
get (`expect`), then recorded in one maintainer session: `nooma doctor --record
testdata/llm/reminders [vault]`. The command refuses to run under `CI`, sends each case through
the production `classify.BuildPrompt` with no beliefs, writes the response, the provider, the
model, the `now` it told the model and the SHA-256 of the prompt, clears `record`, and never
touches `expect`. It skips a case that already has a response unless `--force`. Replay
(`TestReminderPhrasingSetReadsAsExpected`) rebuilds each prompt and fails on a hash mismatch,
so a prompt change names the cases to record again; a case still awaiting its recording is
skipped and counted. A recording only validates a prompt production can send:
`TestReminderPrompts_AreTheProductionPrompt` runs each case's message, instant, chat turns and
the units they name through brain's capture, as serve wires it, and fails unless the prompt sent
is byte for byte the one the case is recorded against. A case carrying an input production never
renders (an open reminder question or a numbered reminder list: capture passes neither) is
listed in `noProductionInput`, which `TestReminderPrompts_TheUnreachableListOnlyShrinks` keeps
exact, so the list can only shrink.

**The judge phrasing set** (`testdata/llm/judge/`, doc 02 §4) applies the same discipline to the
relation judge. A case is a new unit's `message`, its `candidates` and the outcome a person wrote
down (`expect.judge_outcome`: `new`, `related` or `duplicate`). `nooma doctor --record
testdata/llm/judge [vault]` sends each one through `brain.JudgePrompt`, the prompt capture and
the nightly connect both build, to the vault's `relation_evaluation` provider, and writes no
`now`, since that prompt reads no clock. Replay (`TestJudgePhrasingSetReadsAsExpected`,
`reading.ReplayJudge`) fails on a hash mismatch and reads a response by its effect at the default
thresholds: a `related` below the persist bar, naming a unit it was not shown, or with no type
stores nothing, so it reads as `new`. `TestJudgePhrasingSetPinsTheSharedDayRule` keeps the
cases the shared-day rule was written for. `nooma doctor --reading` does not send this set.

`nooma doctor --reading` (opt-in, about 50 live calls; a plain `doctor` makes none) sends the
same set to the vault's provider and reports "reminder reading: k of n", ADR-0033's reversal
criterion (90%), which counts only the reminder fields (`remind_request`, `reminder_intent`,
`question_answer`, `choice_number`, `reminder_target`). A wrong title, day-only flag or
check-in outcome does not make a phrasing misread; each has its own line: "titles: k of n
date-free and short", "day only: k of n bare dates read as bare dates", "named times: k of n
kept their time", and the `task_checkin_outcome`, `nudge_outcome` and `relation_outcome` rates.
One **hard** line, "stop false positives: 0 of N negatives", counts every phrasing that does not
expect a stop. It fails doctor when it is not 0, when the provider cannot be reached, and when no
provider is bound, so a run that measured nothing is never a pass. A prompt change is
judged by these numbers.

### `testdata/days-pass/` — what the user would have seen

Reminder bugs shipped while every unit test was green, because the tests exercised arithmetic,
never a real phrase living through real days. Two kinds of golden live here:

- **`<rule>-*.txt`** (`TestI17_DaysPassAndARecurringReminderKeepsRinging`, L2): recurrence
  arithmetic over 400 days.
- **`conversation-*.txt`** (`TestDaysPass_RecordedConversations`, L3,
  `test/integration/days_pass_conversation_test.go`): the gate. Each scenario does the following:
  - sends recorded phrasings from the set above, replaying each one's real reading, through the
    channel's capture handler over a real migrated vault with the serve wiring;
  - runs the check pass every `scheduler.ProactiveCheckInterval`, the digest included, for up to
    five weeks, with the server down for days in the middle;
  - writes one line per message, `Fri 2026-10-23 09:45 → <text>` from Nooma and `← <text>` from
    the user, and a `··` line for each check-in a message answered, read from the decision_log
    (`·· check-in "Comprar café": engaged`), because an answered check-in and an unanswered one
    send nothing more either way.

  A reading that names a date is replayed only on the day it was recorded on, unless the scenario
  marks it late and its header says so. The chat answer and the relation judge are fixed
  placeholders, because no reminder decision reads them. Nightly consolidation does not run in the
  walk, though serve's scheduler runs it: no golden depends on it today, since a unit with an armed
  reminder is excluded from it, but five weeks with no nightly run is an assembly serve never has.

Regenerate with `go test -tags integration ./test/integration/ -run TestDaysPass -update`, and
read every changed line against doc 02 §7. A line that is wrong is a product bug to report, never
a golden to bless. The gate runs in `make test-integration`, so `make check-all` and CI's
integration job run it.

### Trying a message against the real model: `nooma try-chat`

The goldens above replay a recorded reading, so they say nothing about what the configured model
reads today. Before suggesting a message for someone to type into Telegram, try it:

```sh
cp -r ~/.nooma/<you>.nooma /tmp/try.nooma          # a COPY: the tool writes captures
TZ=America/Argentina/Buenos_Aires nooma try-chat /tmp/try.nooma \
  "mañana tengo dentista a las 10" "es a las 11" "avisame solo 1 hora antes"
```

Each message goes through `channels.CaptureHandler` in one in-memory conversation, with serve's
`wireBrain` and the vault's own provider, as if from its first allowed chat. The output is a
`← message` / `→ reply` pair per message, then every trigger the run armed or moved and every one
it disarmed, with fire times in the process's zone (hence `TZ`). Replies go to an in-memory
channel, never to Telegram, and no poller, scheduler or HTTP server starts. The vault path is
required, never the default, and a vault held by a running serve is refused (the lock is an OS
lock, so a copied lock file holds nothing). The database runs in WAL mode: copy the whole folder,
so the `-wal` file travels with it, and the copy reads what serve had written. It calls the real
provider and spends its tokens, so it is a developer's tool, not a test.

---

## 6. CI gates

All of the following runs on every PR and blocks the merge:

| Gate | What it verifies |
|---|---|
| `golangci-lint` | Includes `depguard` and `forbidigo` — §1 and §2 are not optional. Runs against every build-tagged file too (`.golangci.yml`'s `run.build-tags`), not only the default untagged build — a linter that only ever sees L1/L2 code would silently exempt `test/integration/**` and any future `e2e` file from every rule in this table. `pendingimpl`-tagged files (`test/conformance/`) were a deliberate exception while I01/I03/I21 anchored to symbols that did not exist yet, so linting them would have reported those as permanent errors — they stayed out of `run.build-tags` until each anchor was promoted (§8 point 5). I21, the last one, was promoted in `m1b-pipeline` PR 8a; no file carries the `pendingimpl` tag today |
| `go vet` | — |
| L1 + L2 tests with `-race` | The core and the invariants |
| L3 tests with `-race` | Migrations and store against real SQLite |
| `internal/core/` coverage | ≥ 90 %, hard floor |
| `templ generate` leaves a clean tree | The committed `_templ.go` files are current (ADR-0008) |
| Schema golden | Apply all migrations from scratch and compare the resulting schema against a versioned dump |
| docs↔code sync | See below |

**The recordings gate** (`scripts/recordings-complete.sh`) is a step of the `lint` job, so the
`protect-main` ruleset already requires it. It runs once per set, on `testdata/llm/reminders/`
and on `testdata/llm/judge/`, and fails while any of their phrasings still reads `"record": true`, and rejects a vault path, a ULID-shaped
id or an e-mail address in any of them. **It is the one gate `make check-all` does not run, on
purpose:** `check-all` runs before every push and has to pass while cases still await their
recording; the script is tested directly (`test/harness/recordings_complete_test.go`), like
`docs-sync.sh`. A PR that adds phrasings is therefore red until the maintainer records them.

**Schema golden** deserves a note: it is the gate that stops the real schema from drifting away
from [`03-data-model.md`](03-data-model.md). A migration that changes a table without updating
the dump fails CI, and the dump's diff is what gets reviewed in the PR. The committed dump lives
at `testdata/schema/structure.golden` (the structural projection compared against doc 03) and
`testdata/schema/ddl.golden` (the raw, normalized DDL, self-diff only); `make schema-golden`
regenerates both from the embedded migrations.

**docs↔code sync**: the README already declares the rule ("either the code gets fixed or the
doc gets updated in the same PR"). The executable version: a PR touching `internal/core/**`
must also touch `docs/02-cognitive-core.md`, or carry the `no-spec-change` label. The label
exists because there are legitimate changes that do not alter the specification — refactors,
performance. But applying it is a conscious act that gets recorded, not an oversight.

**L4 (e2e) and the cross-compilation matrix run on every PR too**, per
[ADR-0013](adr/0013-cross-compile-targets.md) — the matrix across seven targets: `linux` on
`amd64`/`arm64`/`arm`, `darwin` on `amd64`/`arm64`, `windows` on `amd64`/`arm64`. They live in
`main.yml` rather than `ci.yml` because they are the slow jobs, and each matrix leg posts its own
status check.

What does **not** run on every PR: driver benchmarks. Those run before release.

**The release runs on a tag, never on a PR** ([ADR-0060](adr/0060-releases-are-built-by-goreleaser-on-a-tag.md)).
`release.yml` fires only on a pushed `v*` tag, with `contents`, `packages` and `id-token` write
and nothing else, and runs goreleaser (`.goreleaser.yaml`): ADR-0013's seven targets as archives,
`checksums.txt` signed keyless by cosign, the GitHub Release, and the image
`ghcr.io/rengo/nooma` for `linux/amd64`, `arm64` and `arm/v7` from
`deploy/docker/Dockerfile.release`, `:latest` only off a prerelease. No PR can exercise it, so
`test/harness/release_test.go` reads both files as data on every PR: the goreleaser targets
equal ADR-0013's matrix and `make cross-compile`'s list, the stamp is the Makefile's, and the
trigger and permissions are those above. Nothing runs `goreleaser check` locally; the first
real run is the first tag.

Cutting a release is pushing an annotated tag on a `main` commit (ADR-0015):
`git tag -a v0.5.0 <sha> -m v0.5.0 && git push origin v0.5.0`. To verify one, download
`checksums.txt` and `checksums.txt.sigstore.json` beside the archive. The identity is
`release.yml` on a `v*` tag, so a signature from any other workflow or ref fails:

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github\.com/rengo/nooma/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
sha256sum --ignore-missing -c checksums.txt
```

A distinction the matrix earns its keep by not blurring: cross-compilation proves the code
**builds** for a target, never that it **behaves** there. Platform behavior needs a test that names
the platform, which is why `integration (windows)` and `e2e (windows)` run the L3 and L4 suites on
`windows-latest`. The distinction was not theoretical: `windows/amd64` cross-compiled green from
the day the harness landed, while the SQLite store could not open a vault on Windows at all.

Those two are **separate jobs, never matrix legs of the Linux ones**. Matrixing a job renames the
check it posts, so `integration` and `e2e` — both required contexts — would stop posting under the
names the ruleset waits for, and every merge to `main` would block on a check that never arrives.
They also invoke `go test` directly instead of their `make` targets, because `make` is not on PATH
on GitHub's Windows runners; the duplication is deliberate and is the only one in the workflows.

### Three layers: gates, `CLAUDE.md`, and skills

Part of Nooma's development is done with AI assistants. That does not change the rules, but it
does add two places worth putting them before the gate catches them:

| Layer | What it holds | Who it governs | When it acts |
|---|---|---|---|
| **CI gates** | Everything a machine can verify | Everyone | After the fact |
| **`CLAUDE.md`** (root) | The non-negotiables, always loaded | The assistant, every session | Before the fact |
| **`.claude/skills/`** | Decision procedures CI cannot see | The assistant, by trigger | Before the fact |

**Precedence rule: if a rule can be an automated gate, it is a gate — not a skill.** A skill is
an instruction to a model, and therefore probabilistic; a lint is deterministic. Turning a gate
into a skill downgrades a guarantee into a suggestion.

The argument that settles it: Nooma is AGPL and expects third-party contributions. A skill
governs the assistant of whoever has it loaded. CI governs everyone — the external
contributor, a different model, and the same assistant with a compacted context.

What does belong in skills is what CI **cannot** see: whether the conformance test was written
before the implementation, which level a test should have gone to, whether a new decision
belongs in `core/` or `brain/`, and — the most dangerous gap — that weakening a conformance
test to make it pass **also makes CI pass**.

Current skills: `nooma-core` (dependency rule and injected clock) and `nooma-testing`
(taxonomy and conformance discipline). **Skills point at these docs, they do not restate
them**: a skill that copies content drifts, and then there are two sources of truth fighting
each other again.

---

## 7. Conventions

- **Commits**: conventional commits. A commit is a reviewable unit of work: the change, its
  tests, and its doc together. No "wip" or "fix tests" as separate commits.
- **PRs**: soft ceiling of 400 changed lines, counted as **implementation plus docs** — the lines
  a reviewer must judge against the design — separately from **test** lines. Above that ceiling,
  split into chained PRs. A PR nobody can genuinely review is a PR that gets approved without
  review.
- **Branches**: trunk-based, short-lived.
- **ADRs**: every architectural decision is a new ADR. An `Accepted` ADR is never edited.
- **Migrations**: SQL embedded with `go:embed`, versioned with `PRAGMA user_version`, applied
  when opening the vault. **A published migration is never modified** — write the next one.
  There are real users' vaults on the other side.
- **Calibratables**: every number in the doc 02 §13 table is a named constant in exactly one
  place. A threshold literal buried in a function is a number nobody will be able to calibrate
  when real data arrives. **This rule is a gate, not a convention** —
  `test/conformance/calibration_doc_test.go` reads §13 and fails when a row names a core symbol
  that does not exist, is not a constant, or does not hold the number the row documents. It was
  made a gate because as a written convention it was violated four consecutive times inside
  `m2b-consolidation-core`, twice with the instruction explicit in the implementer's brief, and
  every violation passed CI. §13's Default column therefore leads with its value; prose follows
  after an em dash. The gate covers the table-to-code direction only: a core constant absent
  from §13 does not fail it, because the table remains the authority on what is calibratable.
- **Language**: everything in the repository is in English — code, identifiers, comments,
  commit messages, docs, skills, and UI copy. Nooma is an AGPL project that expects community
  contributions; English is the entry condition, not a preference. UI internationalization is
  deferred, not ruled out.

**The ceiling counts test lines apart from implementation and docs** because §7's own
justification for it is reviewability, and in this repository test lines are not slack. Measured
across `m2a-weight-focus`'s links:

| Link | Changed lines (total) | Implementation + docs | Test lines | Impl + docs vs 400 |
|---|---|---|---|---|
| 1 — `feat/core-weight-decay` (#136) | 604 | 99 | 505 | 0.25× |
| 2a — `feat/core-weight-revive` (#137) | 556 | 117 | 439 | 0.29× |
| 2b — `feat/core-weight-resurface` (#140) | 1751 | 265 | 1486 | 0.66× |
| 3a — `feat/core-focus-priority` | 1006 | 319 | 685 | 0.80× |

Under the old total-line count, every one of these tripped the ceiling, 2b by 4.38×. Under
implementation-plus-docs, none does — 3a comes closest, comfortably inside at 0.80×. In each
link, the bulk is the suite proving the implementation, not the implementation: Judgment Day on
link 1 showed a **linear** decay curve passing a fully green suite at 100 % statement coverage,
and the response — concrete value pinning, mutation verification, boundary tables — costs test
lines rather than lines of reasoning. Link 2b grew from 806 to 1751 across three review rounds
that found a CRITICAL each time; link 3a's 685 test lines are what killed 13 mutants per judge
across two independent adversarial rounds. Charging lines like these against the same 400-line
budget as the code under review would pressure the one thing that has actually been catching
defects here.

This does **not** mean test lines are exempt from review, and a test suite can still grow too
large to review on its own — it means the ceiling now measures what a reviewer must judge against
the design, and a 685-line suite still has to be read, just against that bar rather than the
implementation's.

---

## 7.1 Open questions the harness has measured but not answered

These are recorded, not decided. Each carries the evidence that produced it, so the decision can
be made from numbers rather than re-derived from scratch.

### Property-test seeding has one instance and no convention

`internal/core/weight/decay_test.go`'s `propertySeed` derives a per-run seed from
`hash/maphash.MakeSeed`, logs it, and accepts a `-weight-seed` override so a failing run
reproduces exactly. It replaced a fixed seed whose blind spot was **permanent rather than
unlucky**: a judge narrowed a clamp to `decayRate < -0.001` and the whole suite stayed green,
because triggering the gap needs three sampled dimensions to align in one iteration and a fixed
seed either lands there or never does, identically on every CI run forever.

Measured after the change, across four independent runs of 200/200/200/60: the mutant is caught
**~90 %** of the time — a range, not a property of the code.

`internal/core` forbids `time.Now`, `math/rand` and `os.Getenv`, in `_test.go` as much as in
production, so `maphash` is the sanctioned source. **The open question is whether every property
test in this repository adopts per-run seeding, or whether deliberate boundary sampling is the
better answer where the interesting region is known.** `m2b` will write more of them.

### Agent worktrees live inside the repository and interact with it

`.claude/worktrees/` holds throwaway worktrees for review agents. Three incidents in one session
traced to it: a mutation left uncommitted in the main tree after a review round; a planning
artifact committed into a code branch; and a worktree swept into the index as a gitlink by
`git add -A`. The path is now gitignored, and the standing rules are: **stage by explicit path,
never `git add -A`**, and give every agent that mutates source to verify a test its own isolated
worktree — reviewers and fix agents alike, not only reviewers.

Note for anyone delegating: `.atl/` is gitignored, so a skill registry there does **not** exist
inside an isolated worktree. `.claude/skills/` is tracked and does. Pass absolute paths.

---

## 8. Definition of Done for the harness

The harness is ready when, over a repo with no business logic:

1. `go build ./...` works on a clean machine without installing extra tools.
2. `golangci-lint run` passes, and an import of `internal/store` inside `internal/core`
   **fails**.
3. A `time.Now()` inside `internal/core` **fails** the lint.
4. The four test levels run with their tags, even if nearly empty.
5. There was at least one conformance test per structural invariant (I01, I03, I13), watched
   failing red because there was no implementation yet.
6. CI runs every gate in §6 and blocks the merge.
7. Migrations apply from scratch and the schema golden matches
   [`03-data-model.md`](03-data-model.md).
8. `LICENSE` with AGPL-3.0 ([ADR-0004](adr/0004-license.md)).

Point 5 is the one usually skipped and the one that matters: the harness is not proven until
you have watched it fail for the right reason.

---

## 9. Build order

The harness and the ADR-0001 spike overlap: the spike needs a repo to live in, and the release
CI needs the spike's result. The sequence that unties the knot:

1. **Minimal repo**: `go.mod`, empty layout, lint with the rules from §1 and §2, CI running
   lint and L1. No logic.
2. **ADR-0001 spike** against the seven criteria in the ADR. It lives on a branch and **is not
   merged**: it is an experiment, and its output is an ADR, not production code.
3. **Close ADR-0001** — accepted, or superseded by the one that picks the fallback.
4. **Rest of the harness**: migrations, schema golden, the four test levels, the golden sets
   empty but with their format defined, the complete CI.
5. **M0** as laid out in [`05-build-plan.md`](05-build-plan.md).

Step 2 is the only place in the whole project where code is written to be thrown away. It
should be thrown away: a spike that gets merged stops being a spike and becomes debt with good
PR.

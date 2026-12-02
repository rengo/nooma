# Nooma

A personal digital brain: a self-contained Go binary over a portable per-user vault (a folder
with SQLite inside). Licensed AGPL-3.0.

**Status**: M3 closed (2026-08-24). The binary captures, recalls, sleeps and speaks. It captures
and recalls (M1): `nooma init`, configure a provider, `nooma serve`, capture via the API and via
`nooma capture`, ask a real question and get a real recall, correct what was captured. It sleeps
(M2, closed 2026-08-19): a scheduled nightly consolidation that archives what went cold, connects
what belongs together and derives beliefs, with the `decision_log` telling the story. It speaks
(M3): a Telegram channel that pushes a due trigger, delivers a morning digest, fires an ephemeral
timer and asks its own check-ins. And it **asks about what it is not sure of** (`m3e`, closed
2026-09-16): a relation the nightly job judged into the uncertain band reaches the morning digest
as a question naming both endpoints, and the answer raises its confidence or deletes it. All
against a real migrated vault, on Linux and Windows.

**M4 is the mirror: the complete UI**, shipped 2026-10-29: `m4a` (Today, cookie login,
`--no-ui`), `m4b` (units browse, search, detail, capture and correction), `m4c` (a focus held
by hysteresis and fed by relation adjacency, shared by Today and the digest), `m4e` (beliefs:
list by facet, edit, claim on save, retire, and a nightly derive that never brings back what the
user retired or overwrites what they edited), `m4e-activity` (`/ui/activity`: the
`decision_log` newest first, an edit's pre-image shown, read-only), `m4e2` (`/ui/admin`: five
settings changed and logged, the learned thresholds and the nightly job's status read-only),
`m4d` (`/ui/graph`: one unit's bounded neighbourhood as an SVG the server draws, with no
JavaScript of its own, each relation confirmed or deleted in place; ADR-0050) and `m4f`
(`/ui/timers` lists and cancels the live timers through the chat's own cancel, and Today's
relation question is answered in place by its id).

**M5 is the learner**, shipped 2026-10-29. Every verdict is a typed signal (ADR-0052). Each
night a relation type's bar moves one step on fresh evidence, and a link below its bar goes
dormant rather than deleted (ADR-0053). Goals are asked about in the morning digest and answered
by naming them (ADR-0054). Their cadence is learned, and an Admin save pins it (ADR-0055).
`/ui/learning` says what was learned and lets the user undo or release it (ADR-0056).

Outside the plan: recall reads a time window and the topic's words (ADR-0048). Ahead of M6:
Nooma runs unattended on a server in Docker; `nooma backup` writes a verified snapshot daily, and
rclone crypt, outside the binary, uploads it encrypted (ADR-0049,
[`docs/08-deploy.md`](docs/08-deploy.md)). A `v*` tag releases signed binaries for the seven
targets and a multi-arch image at `ghcr.io/rengo/nooma`, which the server pulls (ADR-0060; first
release v0.5.0).

**M6 is release polish**, in progress: export/import, a complete `doctor`, `reindex` and Telegram voice
notes (ADR-0062) have shipped; the public README and the 1.0 candidate remain.

Both M3 list items left deliberately open are closed: which relation an inbound confirmation
answers (`m3e`), and a timer's list and cancel from chat (ADR-0051: `TimerRepo.Pending` lists the
live timers into every prompt, and a cancel binds one through that list). `internal/core/` holds
the brain's decision logic.

## Documentation

| Doc | What it defines |
|---|---|
| `docs/02-cognitive-core.md` | **Source of truth for behavior.** The brain's invariants |
| `docs/03-data-model.md` | Complete SQLite schema |
| `docs/07-functional.md` | What Nooma does, as flows and a status table (descriptive; doc 02 governs) |
| `docs/06-harness.md` | How it gets built: layout, tests, CI gates |
| `docs/adr/` | Architecture decisions in force |
| `docs/README.md` | Full index and reading order |

## Non-negotiables

1. **`docs/02-cognitive-core.md` governs.** If the code and that doc diverge, either the code
   gets fixed or the doc gets updated **in the same PR**. Never left to drift silently.
2. **An `Accepted` ADR is never edited.** A new decision means a new ADR that supersedes it.
3. **`internal/core/` is pure**: zero I/O, zero `time.Now()`, zero external dependencies. The
   current instant arrives through the `Clock` port.
4. **A conformance test is written before its implementation**, and when it fails it is not
   weakened: fix the code, or change doc 02 + its ADR.
5. **No test touches the network or a real LLM.**
6. **Nothing is deleted in the vault**: archiving is a state transition.
7. **Safe defaults are structural, not warnings.** Without `allowed_chat_ids` the channel does
   not start; with a non-loopback bind and no token, the server does not start.

## Project skills

Load them with the `Skill` tool when their trigger applies:

| Skill | When |
|---|---|
| `nooma-core` | Touching `internal/core/**`, `internal/brain/**`, or `internal/ports/` |
| `nooma-testing` | Writing or changing tests, invariants, or `testdata/` |
| `nooma-pr` | Naming a branch, opening a PR, or merging one |
| `nooma-pm` | Start of every session: the main session's PM role |

Skills are a **pre-gate**: they keep you from reaching the gate. The CI gate is what
guarantees. If a rule can be an automated gate, it is a gate — not a skill.

## Working mode

The maintainer works as the **client**; the main session acts as **PM** and must load the
`nooma-pm` skill at the start of every session. The PM delegates to three subagents
(`.claude/agents/`), merges to main, and the client tests on main.

| Agent | Role |
|---|---|
| `nooma-dev` | Implements a work unit (TDD), opens and updates the PR, never merges |
| `nooma-qa` | Validates behavior on the PR head with no real LLM or network; verdict PASS/FAIL |
| `nooma-reviewer` | Reviews the diff and posts `Reviewer verdict: APPROVE` or `CHANGES REQUESTED` on the PR |

## Workflow

`main` is protected by a GitHub ruleset: direct pushes are rejected for everyone, with no
bypass. Every change goes through a branch and a PR — one PR per step of
`docs/06-harness.md` §9, or per work unit thereafter.

Two commands, and the difference matters:

- **`make check`** — the fast loop: lint, L1/L2 tests, build. Seconds. Run it constantly.
- **`make check-all`** — every gate CI blocks on that a Makefile can run locally: adds L3, the
  schema-golden regeneration-diff check, the `internal/core` coverage floor, the seven-target
  cross-compile matrix (ADR-0013), and L4. **Run this before opening a PR.**

`make check` is deliberately not full CI parity, because L3, the coverage floor, the matrix and
L4 all cost real time. If you add a blocking CI job, add it to `check-all` too — unless it needs
PR metadata a Makefile cannot produce.

One CI gate `check-all` cannot cover: `docs-sync.yml`'s `internal/core/` <->
`docs/02-cognitive-core.md` sync check. It decides on a pull request's base branch and label
list, which only exist once a PR is open on GitHub. Its logic still ships as
`scripts/docs-sync.sh` and is tested directly, without GitHub Actions.

One gate that `check-all` runs **on purpose not**, and the rule above does not apply to:
`scripts/recordings-complete.sh`, a step of `ci.yml`'s required `lint` job. It fails while a
phrasing in `testdata/llm/reminders/` or a judge case in `testdata/llm/judge/` still awaits its
recording (`"record": true`), so
a PR that adds phrasings stays red until the maintainer runs `nooma doctor --record`. `check-all`
runs before every push and has to pass while those cases still await it. The script is tested
directly (`test/harness/recordings_complete_test.go`); `docs/06-harness.md` §6 says the same.

Skills that cover the details: `nooma-pr` (branch naming, opening the PR, merging),
`work-unit-commits` (how to slice commits), `chained-pr` (splitting when implementation plus docs
exceed 400 lines).

`nooma-pr` lives in this repository on purpose. An earlier version of this line pointed at a
generic `branch-pr` skill installed in one maintainer's home directory, which demanded an
approved linked issue, `type:*` labels and a PR template — none of which exist here, and one of
whose rules would have rejected `spike/` and `plan/` branches this repo already uses. A project
that expects outside contributions cannot keep its PR rules outside the project.

## Conventions

- Conventional commits. One commit = one reviewable unit of work (change + tests + doc).
- PRs with a soft ceiling of 400 lines, counted as implementation plus docs — the lines a
  reviewer must judge against the design — separately from test lines; above that, chained PRs.
  `docs/06-harness.md` §7 carries the measurement that produced the split.
- **Everything in the repository is in English**: code, identifiers, comments, commit messages,
  docs, skills, and UI copy. This is an AGPL project expecting community contributions.
- A published migration is never modified: write the next one.

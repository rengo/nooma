# 02 — Cognitive core (canonical specification)

This document defines the **invariants of the brain**, independent of the stack. It is the
source of truth for behavior: any implementation (or change) is validated against it. The
NUMBERS are calibratable defaults (see §13); the MECHANISMS are fixed.

## 1. The unit — the atom

Everything captured is a **unit**: `type`, `content` (normalized text), embedding, `status`,
weight, structured data, provenance, and timestamps.

- **Types** (plain text, no DB enum): `task`, `mental_load`, `event`, `knowledge`,
  `procedural`, `emotional`, `list`, plus the derived `structured_ref` (anchor for N
  measurements) and `insight` (trend derived from a metric).
- **Status**: `pool` (active) | `archived` (cold, weight ≈ 0) | `superseded` (replaced
  insight) | `incomplete` (a capture waiting to resolve an ambiguity, e.g. a reference to a
  person; no embedding until promoted; promoted with what it has, or archived if still
  unresolved, after 24 h during consolidation — see §6.1).
  - Hard rule: every LIVE read surface excludes `superseded` and `incomplete`. Filtering
    positively (`status = 'pool'`) excludes them for free.
  - This is `unit.Status.IsLive()` (`internal/core/unit`): `true` for exactly `pool`, defined
    as the positive test `status == pool` rather than a negation list — a negation list would
    silently admit a status added later, a positive filter excludes it for free. The predicate
    takes no clock and no arguments; liveness is a property of the status value, not of time.
  - **Legal transitions** (`unit.ValidateTransition`, `internal/core/unit`): `pool → archived`,
    `pool → superseded`, `archived → pool`, `incomplete → pool`, `incomplete → archived`. No
    other pair is legal, including every self-transition (`pool → pool` would let a write
    change nothing while still logging an effect). `incomplete → archived` is where an
    unresolved `incomplete` unit lands when it expires: the status vocabulary has no `expired`
    member, and nothing is ever deleted, so `archived` is the only place left for it.
- **`event_at` vs `created_at`**: when the thing happens/happened vs when it was ingested.
  `due_at` for deadlines. Never mix them.
- **Nothing is deleted.** Archiving is a state transition, not a removal.

## 2. Weight, decay, temperature (lazy-write model)

Weight decays continuously (Ebbinghaus curve):

```
effective_weight = weight * exp(-decay_rate * Δt)     # Δt since last_touched_at, in days
```

`Δt` is clamped at zero: when `now` is before `last_touched_at` — clock skew across a restart,
a backdated import — the formula behaves as though `Δt` were 0 and returns `weight` undecayed
rather than inverting into a value larger than what was stored. `decay_rate` and `weight` are
sanitized the same way, and for the same reason — `classify`'s LLM output validates only that
each is a number, no sign and no range, so `core` cannot vouch for either any more than it can
vouch for `now`: a negative `decay_rate` is treated as 0 (no decay), and a negative `weight` is
treated as 0 (a negative weight has no meaning in this model — weight is how much something
matters, not a signed magnitude). `effective_weight ≤ max(weight, 0)` holds for every **finite**
input, after this sanitization, including `decay_rate ≤ 0`: this is a postcondition over the
sanitized inputs, not a claim about whatever was passed in (`internal/core/weight.Effective`).

The word `finite` is load-bearing and was earned twice. `NaN` and `±Inf` are **not** sanitized,
because every comparison against `NaN` is false — so `weight < 0` and `decay_rate < 0` both
no-op and `NaN` propagates to the result, which satisfies no ordering at all. Nothing on the
ingestion path can produce one: `classify` decodes through `encoding/json`, which cannot read a
`NaN` or `Infinity` token. The exposure is the columns themselves, which carry no `CHECK`, so a
corrupted row or a future arithmetic slip elsewhere could still store one — including a route
easy to miss: `weight = +Inf` combined with a `decay_rate * Δt` product large enough for
`exp(-decay_rate * Δt)` to underflow to exactly `0.0` also reaches `NaN` (`+Inf * 0.0` is `NaN`
under IEEE 754), the same rule that already applies to `decay_rate = +Inf` with `Δt = 0`. A bare
`weight = +Inf` does **not**, on its own, avoid this: with a `decay_rate`/`Δt` pair too small to
underflow the exponential, `weight * exp(...)` stays `+Inf`, not `NaN` — which shape a given
`weight = +Inf` reaches depends on the accompanying `decay_rate` and `Δt`, not on `weight` alone.
The guarantee above
is stated over finite inputs rather than widened to cover a case the code does not handle,
because an earlier revision of this very paragraph claimed the postcondition held "for every
input" when it did not, and the correction must not reintroduce the same over-claim one
boundary further out.

**What is persisted changes only on discrete events**; decay is computed on read, never
written on every read:

- Persisted: `weight` (value at the last event), `last_touched_at`, `weight_decay_rate` (λ).
- **Revive** (direct use): boosts **asymptotically toward a ceiling**, never additively with a
  clamp: `weight' = e + revive_gain * (weight_ceiling - e)`, where `e` is the unit's effective
  weight at the instant of use. **The boost applies to the effective weight at that instant,
  never to the persisted `weight`.** Boosting the persisted value would make decay freely
  reversible and `weight` a monotone ratchet, and this document's entire lazy-write model would
  be decorative. The asymptotic shape is bounded by construction — **for `e < weight_ceiling`**,
  `weight'` never reaches or exceeds `weight_ceiling` — needs no clamp, and is strictly
  increasing in `e`. That bound is over the boost's own contribution, not over every input: when
  `e` is already at or above `weight_ceiling`, the gain term floors at zero and `weight'` equals
  `e` exactly, which can equal or exceed `weight_ceiling` itself if `e` already did. An additive
  boost with a clamp collapses every unit already near the ceiling onto the same value,
  destroying the ordering the hysteresis margin exists to protect. `last_touched_at` is always
  reset to the instant of use, **even when `e` is already at or above `weight_ceiling`** and the
  boost therefore raises nothing: `last_touched_at` is the vault's record of *direct* use, and a
  direct use at the ceiling is still a real decision worth recording, not the no-effect no-write
  case §11 describes. That write is effective-weight-neutral by construction — the pair
  `(weight, last_touched_at)` and the pair `(e, now)` denote the same decay curve, so the
  formula at the top of this section returns the same value at every future instant from either
  — which is exactly why moving the clock there costs nothing observable while still recording
  that the use happened. When `weight'` would be `NaN` or `±Inf` — `weight` or `weight_decay_rate`
  carries no `CHECK` constraint, so a corrupted row or a future arithmetic slip could still
  produce one — **Revive refuses to persist it** rather than coercing it to a finite number:
  coercing to 0 would drive the unit under `weight_threshold` and archive it on the strength of a
  read error, a destructive state transition; refusing leaves the corruption visible and
  untouched for `doctor` or a later repair path to find (`internal/core/weight.Revive`).
- **Resurface** (related signal): F2's asymptotic boost applied to a **target that shrinks
  with graph distance**, instead of Revive's fixed `weight_ceiling`. For every unit `v`
  reachable from a boosted unit within `resurface_max_hops` hops: `gain(v)` is the
  **maximum**, over every path `p` to `v` no longer than `resurface_max_hops`, of the
  product of that path's edge strengths times `resurface_attenuation^|p|`; `target(v) =
  gain(v) * weight_ceiling`; and the write is `weight' = e + revive_gain * (target(v) - e)`,
  the same asymptotic shape Revive uses, only toward a lower ceiling. **The gain scales the
  target, never the step**: scaling the step instead would let a unit merely adjacent to
  something used daily converge on the full ceiling over repeated passes, so the
  neighbourhood of anything hot would become permanently hot and decay would never bite.
  A unit reachable by more than one path takes the **maximum** gain among them, never the
  sum — one rule for combining graph evidence, so a unit's boost never depends on how many
  redundant edges happen to connect it to the origin. Traversal is **undirected** (§4: a
  relation's direction is what the judge said, not a canonical form) and, where two units
  are joined by more than one edge, the strongest is used, by the same max rule. The origin
  of a resurface pass is never itself a recipient. Propagation terminates on a cyclic
  relation graph **by the hop bound alone**, never a runtime timeout: gain strictly
  decreases along a path, and depth is capped.
  **Both halves of the write rule matter together, because the first alone reads as a
  bug**: a resurfaced unit's `last_touched_at` **is reset** to the instant of the pass —
  `weight` is defined as the value at `last_touched_at`, so writing one without the other
  would let the very next read re-apply the whole stale `Δt` to a value that was never true
  at its own timestamp — **and** a unit already at or above its own target gets **no write
  at all**, not a zero-delta entry: no weight write, no `last_touched_at` reset, no
  `decision_log` row downstream. The second half is what stops propagation from making a
  unit *look* directly used — most neighbours of a hot unit are already warmer than
  propagation could make them, and their clocks are never touched — and it is safe together
  with the reset because a resurfaced unit converges on `gain * weight_ceiling`, never on
  `weight_ceiling` itself, so restarting its clock from a graph-distance-bounded level is
  harmless. **At the default calibration, spreading activation alone can never lift a unit
  above the archive threshold at maximum hop distance**: `resurface_attenuation ^
  resurface_max_hops * weight_ceiling ≤ weight_threshold`, which happens to land as an exact
  equality at the shipped defaults — a coincidence of the chosen numbers, not a designed
  identity, since `weight_threshold` is ⚙ recalibratable per user. This is the guarantee that
  makes it safe to run resurface on every capture: only direct use, or a strong immediate
  neighbourhood, keeps something out of the cold. That guarantee assumes **relation strength
  stays in its own domain, `[0, 1]`** (§4): the cycle-termination argument above depends on
  `strength ≤ 1` explicitly, and `strength` carries the same "no sign, no range" exposure as
  `weight` and `weight_decay_rate` — the relation judge's JSON decode validates only that it is
  a number, and the schema's `strength` column carries no `CHECK`. Resurface clamps an edge's
  strength to at most `1` before it reaches the gain formula, for the same reason Effective
  sanitizes weight and decay_rate: an unclamped strength above 1 is not a stronger relation, it
  is a corrupt one, and left unclamped it can inflate a target past `weight_ceiling` itself,
  defeating the guarantee this paragraph states. **Resurface also refuses rather than
  coerces** when a neighbour's own state, or the graph reaching it, is corrupt — the same
  posture Revive takes above, and for the same reason: a corrupted input would otherwise flow
  straight into an ordinary write. Where Revive's refusal has a natural home in its own return
  value (a single unit, a bool), Resurface fans out over a whole neighbourhood: it reports each
  refused unit's id through a second return value, `corrupted`, separate from the boosts slice,
  so a caller can tell "no boost because the unit is already at its target" (an ordinary no-op,
  above) apart from "no boost because the unit's own state is corrupt" — the second is an event
  worth a `decision_log` row once `m2c` can write one, not a silent drop
  (`internal/core/weight.Resurface`). Two structurally distinct inputs are corrupt, and each is
  validated **where it enters**, not by inspecting the fully-computed boosted weight: a
  `Current`'s `weight` or `weight_decay_rate` that is `NaN` or `±Inf`, checked directly before
  the target/effective-weight comparison runs (an earlier version of this refusal instead tested
  the computed write for non-finiteness, and missed `weight = +Inf` alone — the one shape
  `Effective`'s own non-finite arithmetic does **not** turn into `NaN` — because that comparison
  is a valid, ordinary `true` for `+Inf`, not the `NaN`-always-false quirk this refusal exists
  to catch); and an edge `strength` that is `NaN`, which the graph-building step now detects and
  reports explicitly before the edge is ever discarded, rather than letting it vanish the same
  way an edge to a unit genuinely outside the graph would — a `NaN`-strength edge used to be
  indistinguishable from an absent one, silently making its neighbour unreachable instead of
  reported corrupt (`internal/core/weight.Resurface`, `internal/core/weight.buildAdjacency`).
- Nightly consolidation may materialize decay in bulk (optional, an optimization — the truth
  is always the on-demand formula).

**Initial assignment**: during `classify`, the LLM assigns `weight` and λ. Type orients the
direction (`emotional` → low λ, `task` → high λ); the active beliefs of the self-model
(injected as context) personalize the value: something touching a central goal is born with
high weight and very low λ. Type acts as a prior when the self-model is empty (cold start) and
improves as beliefs get derived.

**The model is told what the two numbers do** ([ADR-0023](adr/0023-the-prompt-states-the-scale.md)).
The decision stays where the paragraph above puts it — the model assigns both — but it stops
assigning blind. `weight` is asked for alongside §6's `weight_threshold`, named with the value
the vault actually uses, and alongside what crossing it costs; λ is asked for alongside its own
half-lives, because a per-day rate is uncalibratable without them.

This was earned. Asked for as bare 0-1 floats, a real model answered `weight: 0.5` and
`decay_rate: 0.3` for "buy coffee" — reasonable answers to "how much does this matter" and
"high for routine tasks" — and the capture was archived **sixty-two seconds later**: 0.5 is
exactly the archive threshold, and any elapsed time makes the effective weight strictly less.
Two consequences worth stating plainly. §6's promise that a unit sitting *exactly* at the
threshold is not archived holds for zero seconds and no longer. And answering was worse than
not answering: a degraded weight falls back to the base prior of 1.0 and lives, so the model
was punished for responding to the question it was asked.

**The cold start is colder than this paragraph reads.** "Type acts as a prior when the
self-model is empty" describes half a mechanism that is currently the whole of it: nothing
injects beliefs into the classification yet, so the model has been asked to *personalize* a
value with nothing to personalize from. Naming the scale is what makes the remaining half —
type, alone — answerable rather than a guess.

**Thermal zones** — emergent, not persisted:

| Zone | Determination |
|---|---|
| Hot | `status='pool'` and appears in the focus (top-N by priority) |
| Warm | `status='pool'` but does not reach the focus |
| Cold | `status='archived'` (its effective weight crossed the threshold during a consolidation), `'superseded'` or `'incomplete'` (both `inFocus` values) |

Warm→cold is done by consolidation; cold→warm/hot by a strong resurface.

The zone classification is **total** over every unit status, not only `pool` and `archived`:
`superseded` and `incomplete` also classify as Cold, regardless of focus membership. This is a
choice, not a derivation — the zone vocabulary is about attention, and neither status is a
candidate for attention — recorded here so it is a property a reader can check rather than a
rule inferred from an untested arm (`internal/core/weight.ZoneOf`). For `archived`, the
parenthetical "its effective weight crossed the threshold during a consolidation" is causal
history, not something re-derived on read: zone classification takes no clock and no other
input besides status and focus membership — **temperature is not a function of time**, it is a
function of two decisions already made.

## 3. Focus — computed, NEVER persisted

"Being in focus" is a **view**: sort the pool by effective priority and take the first N. A
persisted flag would create two sources of truth that desynchronize on their own (priority
rises with time). Invariant: `status='focus'` does not exist.

```
priority = f(effective_weight, temporal_urgency(due_at), age, relation_to_active_focus)
           over the units the focus's type criterion already selected
```

`type` is **not** a term of `f`. It already did its job one step earlier — the task focus and
the load focus are two queries with different criteria over `units` (below), and `type` is the
criterion, not a number inside the formula that ranks what the criterion selected. Reading it as
both would count it twice: once to decide which contest a unit is in, and again to decide where
it places in that contest. A `task` and an `event` of equal effective weight, equal urgency,
equal age and equal adjacency **tie** on priority; the tie is broken by `due_at`, then `id`, never
by type. Reinstating a numeric type term is **additive** — a new term with its own calibration
rows — not a rewrite of this one.

This `due_at`/`id` sequence is the ranking's entire tie-break, reached only when two units'
priorities are exactly equal, not only the type question above. A unit with no due date sorts
after every due unit at an equal priority, however far away that due date actually is, because
`due_at` is compared only between two units that both carry one; when both are due-less, `id`
decides. Priority first, then this sequence, makes the ranking a genuine total order over the
whole pool **when every unit's `id` is unique** — the ordinary case, since `id` is `units.id`'s
primary key and a query drawn from the table returns at most one row per `id`. Two units sharing
an `id` is a caller error the ranking has no way to detect from the data alone: `id` is the last
level this sequence defines, so two entries with the same `id` are indistinguishable once
priority and `due_at` also tie, and their relative order is then left unspecified rather than
resolved by a fourth level that does not exist.

`f` is a **multiplicative envelope over `effective_weight`**, not a weighted sum of normalized
terms:

```
priority = effective_weight
         × (1 + (urgency_max - 1) × temporal_urgency(due_at))     # deadline: multiplicative
         × (1 + age_weight × age + focus_adjacency_weight × relation_to_active_focus)  # nudges: additive, bounded
```

A sum makes the terms commensurable, and they are not: `effective_weight` is the intrinsic
quantity the whole of §2 exists to maintain, and the other three are contextual modulators of
the moment. Under a sum, a unit whose effective weight has decayed to near zero can be lifted to
the top of the ranking by context alone — a deadline on something the brain has already
forgotten would outrank the thing the user actually cares about, collapsing the very distinction
this section opens with. Multiplying by the intrinsic term makes context **amplify** memory
rather than **substitute** for it: every factor is ≥ 1, so `priority ≥ effective_weight` for every
**finite** `weight` and `decay_rate` — the same restriction §2 already states for
`effective_weight` itself, since `priority` computes it as its first step and inherits whatever it
returns — context can promote a unit and can never demote one, and the ranking is monotone in
`effective_weight` at fixed context. `relation_to_active_focus` carries no equivalent finiteness
caveat: it is saturated to `[0, 1]` unconditionally before it enters the envelope, over its own
entire domain (out-of-range, `NaN`, and `±Infinity` alike), so no value it can take ever breaks
this guarantee on its own — a corrupt or out-of-domain adjacency value contributes no promotion
at all rather than an unbounded or undefined one. A deadline is allowed to dominate — it
multiplies, with unbounded relative leverage up to `urgency_max` — while age and adjacency are
nudges whose combined contribution is capped at `1 + age_weight + focus_adjacency_weight` no
matter how many of them fire, because a due date is a hard external constraint and the other two
are not.

A `priority` that is itself `NaN` — inherited from `effective_weight`'s own `NaN`-producing
shapes (§2), since `priority` computes `effective_weight` as its first step and does not
sanitize what it returns — cannot be ranked by an ordinary `>` any more than a raw
`effective_weight` can: every IEEE 754 comparison against `NaN` is false, so it satisfies no
ordering at all. For ranking purposes only, a `NaN` priority is remapped to negative infinity, so
it sorts after every other unit in the pool, including one whose effective weight has decayed to
zero — the same "a corrupted input contributes no promotion, never a crash, never an arbitrary
position" posture this section already takes for a corrupt `relation_to_active_focus` above. The
remap exists only inside the ordering: the `priority` a caller reads back for that unit is the
literal `NaN`, never the substituted `-∞` — hiding the corruption behind a manufactured number
would defeat the entire point of surfacing it rather than coercing it away (§11).

`age` means **ANTI-STARVATION**: it rises `0 → 1` over `age_horizon_days` (15) and stays at 1
beyond it — **the older a unit, the higher it ranks on this term** — reading `created_at`, never
`last_touched_at`. This is the first time this document defines the word: `last_touched_at` is
reset by use and `created_at` never is, so the two together disambiguate "has this been
revisited since capture" from decay's own signal, which already reads `last_touched_at`. A term
reading `last_touched_at` here would count decay a second time under a different name.

Anti-starvation is **bounded and transient**, not a floor. Under the multiplicative envelope,
the age term multiplies `effective_weight` instead of adding to it, and that shape caps how far
it can reach: its entire lifetime leverage is `age_weight` (20 %) over `effective_weight`, it
never grows past `age_horizon_days`, and it re-ranks only among units that still hold weight — a
unit sitting at the archive floor gains no more power from age than a unit brand new does, and
neither is rescued once its weight is gone. At the base decay rate, an untouched unit's priority
genuinely **rises**, peaking at `age_horizon_days` at a few percent above its own day-zero value,
and **declines monotonically thereafter** exactly as decay alone would, scaled by the saturated
nudge. The lift is real but small and time-boxed: a two-week grace window of a few percent
during which a re-ranking among live units can happen, not a mechanism that rescues anything —
an item that has decayed under `weight_threshold` is designed to be archived (§1, §6), and only
an additive term outside this envelope could change that, which is exactly the shape this
section rejects above.

- Weight ≠ priority: weight is intrinsic and persisted; priority is contextual to the moment
  and computed. The formula lives in the application layer (typed, testable, heavily
  calibrated) — migrate it to SQL only if volume justifies it.
- **Two focuses, one table**: task focus (top-N of actionable types — `task` and `event`; a
  meeting in two hours is the strongest possible answer to "what should I be doing", and a
  `list` is a container rather than a thing that can itself be done) and load focus (top-N of
  `mental_load`) are two queries with different criteria over `units`. A third focus = another
  query, not another schema.
- **Anti-jitter hysteresis**: a challenger must beat the incumbent by more than
  `hysteresis_margin` (default 0.05, **relative** — a challenger displaces only when it exceeds
  `incumbent × (1 + hysteresis_margin)`, never an absolute band, because `priority` has no fixed
  scale under the multiplicative envelope above: an absolute 0.05 would mean a 5% margin at
  priority 1.0 and a 1.25% margin at priority 4.0, damping weakest exactly where the contested
  values are largest) to displace it from the focus. `hysteresis_margin`'s stored column carries
  no `CHECK` constraint, so a configured value outside `[0, +Inf)` — non-finite, or negative,
  which would invert the margin's own direction — resolves to 0 (no anti-jitter protection that
  round) rather than being trusted as-is (`internal/core/focus.ResolveMargin`, Judgment Day round
  1). Note that this is a deliberate discontinuity, not a limit: an arbitrarily large **finite**
  margin passes through and makes the incumbent effectively unseatable, while `+Inf` resolves to 0
  and protects nothing. `+Inf` is not the end of that trend, it is a value with no valid
  arithmetic — a `priority` of exactly 0 is reachable, and `0 × (1 + ∞)` is `NaN`, which would
  make a corrupted incumbent permanent. This requires remembering the previous focus — in process, at the cost of one un-damped
  transition immediately after every restart,
  since there is no incumbent yet to compare a challenger against. The previous focus is also
  what `relation_to_active_focus` reads (above), so that same first ranking after a restart has
  `previous` empty for both mechanisms at once: `relation_to_active_focus` is 0 for every unit
  and the term vanishes entirely, not only hysteresis. Two effects from one restart, not one.
  (The one reader that does not start empty is `/ui`'s pending-digest mirror, below: it reads the
  focus its own request has just published, so even the first request after a restart orders its
  low-energy digest by adjacency.)
  The previous focus is held per focus, in process, and written by exactly two computations,
  each running its own `focus.Select`: `/ui`'s Today view on every successful request, and the
  morning digest each time one is sent. Nothing else writes it, nothing persists it, and it does
  not expire. A process with no Today view (headless, or reached only through Telegram) still
  holds one once a digest has gone out. A writer replaces both focuses at once, so two
  concurrent writers leave one writer's whole selection, never a mix. A digest whose focus
  cannot be computed is still sent, without adjacency and without moving the incumbent, and
  records `check.focus.unavailable`. Each focus reads `relation_to_active_focus` against its own
  previous focus, as the strongest relation `strength` joining a unit to a member. The digest's
  low-energy `Carry` reads it too, but its items sit on units of any type, so there the previous
  focus is the union of both focuses' members: the digest reads the one it loaded, before its own
  `Select`, and `/ui`'s pending-digest mirror reads the one its request just published, which is
  the one the next digest will load.

## 4. Relations

Directed edges between units: `type` (text: `same_topic`, `derived_from`, …), `strength`
(0–1, returned by the judge: 0.1 a passing mention, 0.9 the new node IS about that relation),
`confidence` (0–1), `created_by` (`system` | `consolidation` | `user`). Unique per
`(from, to, type)`.

- `created_by` matters: explicit user corrections are the strongest learning signal, and "how
  often does the user delete relations from the nightly job?" is THE quality metric for
  connect.
- **Per-user, per-relation-type thresholds** (`relation_thresholds`):
  - `min_confidence_to_persist` (default 0.30) — below this, it is not even stored.
  - `min_confidence_to_surface` (default 0.50) — above this, it is asserted without asking.
  - **Uncertain band [persist, surface)**: it is stored AND asked about in the digest, naming
    both ends (`Relacioné «X» con «Y». ¿Tienen que ver?` / `I linked “X” with “Y”. Are they
    related?`). Confirming raises confidence
    (`GREATEST(current, confirmed_floor)`); rejecting deletes the relation and emits a
    `relation_reject` signal.
  - **`confirmed_floor` is an alias for the relation type's own resolved
    `min_confidence_to_surface`** — no separate constant, no third column on
    `relation_thresholds`, no `§13` calibration row (ADR-0027's "Related decision" section). A
    confirmed relation therefore lands at or above the edge of the band it was in and leaves it
    by construction, since the uncertain band's own upper boundary is inclusive toward
    "asserted." `internal/core/relation.ConfirmedConfidence(current, t)` is the pure function;
    `internal/brain` supplies `t` from the same `ThresholdsFor` → `relation.Resolve` pair every
    other confidence decision here already reads. A confirmation's own signal
    (`relation_confirm`) is still emitted even when the raise is a no-op — the signal records the
    confirmation, not the delta.
  - **How the asking happens**: the daily digest (§7) carries **at most one** relation question,
    appended after `prospection.Carry`'s ranked items and competing with none of them — a
    relation has two endpoints and `focus.Priority` ranks one unit, so there is no honest way to
    make a question rankable. The queue drains **FIFO** (oldest first), never by confidence:
    ranking by confidence would ask first about the relation closest to asserting itself anyway,
    which is the question that matters least. **No question is asked on a low-energy morning** —
    §7's care gate holds back non-urgent items, and a graph question is the most non-urgent thing
    this system produces. A digest with an open question is sent **even when it carries no
    items**: "an empty digest is not sent" is about there being nothing to say, and a question is
    not nothing to say.
  - **Answered from Today too**: Today previews the question the next digest asks, with a yes and
    a no. Each answer carries the question's id, and the relation it is about is read from the
    question store by that id, never named by the page, as the chat's answer is read from the
    store and never from the model. Yes confirms the relation, no deletes it, as the graph does:
    the same signal, the same `relation.*` row naming the question it answered, and every
    question waiting about that relation closes. An id the store does not hold open (answered,
    expired, or its relation gone or dormant) is refused, and nothing is written.
  - **When the asking stops**: a question that `prospection.MaxDigestDeferrals` digests have gone
    out on without an answer transitions to `resolution = expired` — a **state transition, never
    a delete** (nothing is deleted in the vault). The count is digests, not elapsed days, read
    from `decision_log`'s own digest rows the way a held item's deferrals already are: a vault
    whose digests stopped going out expires nothing, which is correct, because it also asked
    nothing. An expired question is never re-surfaced and never answers an inbound confirmation.
    Since a question is asked exactly once, the open pool is bounded at `MaxDigestDeferrals` by
    arithmetic rather than by a second rule.
  - These thresholds are what the learning module tunes per user (§9).
  - When `relation_thresholds` holds no row yet for a given type — relation type is open text,
    so no seed could ever be exhaustive — the two defaults above come from named constants in
    `core/relation`, not a migration-seeded row.

**A duplicate is recorded, not merged.** When the judge answers that a new capture duplicates an
existing unit, the duplication becomes a **relation** between the two and nothing else happens:
the new unit is not superseded, the existing one is not revived, and neither is edited. Both
survive, and the fact that they say the same thing is stored as an edge rather than acted on.

That is deliberate. Merging is a destructive decision made from one model call, and §1's rule that
nothing is deleted applies to content the user actually wrote. This argument is about a decision the
model makes **whole** — it infers that two units are the same, and infers that they should become
one. It does not cover a change the **user asked for** in words: there, only the target is
inferred, and §5 step 4 says what that costs. Recording the duplication keeps
both texts and leaves the merge available later, to a pass that can weigh more than one judgment.

**The direction of a relation is what the judge said, not a canonical form.** An edge runs from
the new unit to the one the judge named, and no ordering is imposed on the pair. Two units
related in both directions therefore hold two rows rather than one. This is a known limitation
rather than a design: deduplicating symmetric edges needs a rule for which direction survives, and
that rule belongs with the consolidation pass that can see the whole graph.

**A judgment that decided nothing writes nothing.** If the judge's answer is `new`, or if it
degrades so far that the outcome, its confidence or its target is missing, no relation is stored
and no decision is recorded. There is no effect to record — the same reason a read writes no row
(§11). A `related` answer with no type decides nothing either, since there is nothing to store it
under. A missing strength is not among these: it reads as 0. A duplicate is stored typed
`duplicate`, whatever type the judge added. **Both judge call sites read a judgment by this one
rule** (`internal/core/relation.Propose`): capture, the nightly `connect` and the recorded judge
set (`internal/reading`). A `relation.Proposal` has no exported field, so outside its package one
can only come from `Propose`, and so never names a unit the judge was not shown. Before they shared it, `connect` also required a type and a strength,
so it dropped every duplicate it found, because the judge is told to omit the type for one.

**A shared day is not a relation.** Two units are related by what they are about: the same
person, place, thing, plan or subject. Falling on the same date or day, or both being on the
schedule, is not a relation by itself, and the judge is told to answer `new` for it (the client's
ruling of 2026-10-27). A calendar already shows what shares a day, and a link made from it is not
harmless: it feeds focus adjacency (§3) and spreading activation (§2), so a dentist appointment
linked to a coffee errand pulls one into the other's place. The rule is in the prompt both judge
call sites build (`internal/brain.JudgePrompt`), and whether a model keeps it is measured by the
judge's recorded phrasing set (`testdata/llm/judge/`, `docs/06-harness.md` §5): a dentist
appointment and a coffee errand on one day must come back `new`, and the same appointment and the
mouthwash that dentist prescribed, on that day, must still relate.

**The judge answers about what it was shown.** A judgment whose target is not one of the
candidates rendered into its own prompt stores no relation
([ADR-0026](adr/0026-the-judge-answers-about-what-it-was-shown.md)). Both judge call sites hand
the model a specific list — capture at most `DedupCandidateK` units, the nightly `connect` pass
exactly one per call — and an answer naming anything else is about a comparison that never
happened.

**And unlike the rule above it, this one is recorded.** The two are different faults and the
`decision_log` keeps them apart: a judgment that decided nothing said too little, while this one
said something impossible, and a model naming a unit it was never given is a fact about the model
worth seeing. The row carries both halves — what was offered and what came back — because
neither is evidence alone (`relation.target_unknown`, and `consolidate.connect.target_unknown`
for the nightly pass).

**The graph view shows one neighbourhood, never the whole graph**
([ADR-0050](adr/0050-the-graph-is-drawn-on-the-server.md)). `/ui/graph` draws one live unit, its
related live units and every relation among them; a relation to a unit that is not live is not
drawn, and its unit neither takes a place nor counts as left out (I02). The neighbours rank by the
highest `strength` among the relations each shares with the centre, then the highest
`confidence`, then id, and at most `graph_max_neighbours` are drawn; how many more there were is
shown as a count. They sit clockwise from the top in that order on one ring
(`internal/core/graph.Neighbours`, `Within`, `Ring`). A relation between two neighbours is drawn
as a curve bent away from the centre (`ChordControl`), so one joining opposite neighbours never
reads as two through the centre; a relation from a unit to itself is not drawn. Viewing writes nothing.

**A relation below its type's current persist bar is dormant** (I49,
`internal/core/relation.Dormant`, the client's answer of 2026-10-27). It happens when the learn
pass (§9) raises a type's bar above a relation stored under the old one. Dormancy is decided at
read time from the stored confidence and the type's resolved bar, the same `ThresholdsFor` →
`relation.Resolve` pair every other confidence decision reads, and nothing is written or deleted.
A dormant relation:
- is not drawn on the graph, so it takes no place on the ring and does not count as left out;
- is not listed on its unit's page;
- feeds no focus adjacency (§3);
- cannot be curated;
- is not asked about: the digest, and Today's preview of it, take the first queued question
  whose relation is awake and leave a dormant one queued, unasked. The queue's own read carries
  each relation's confidence, so the pick reads nothing more than the bars.

One exception is deliberate: a question the digest asked **before** its relation went dormant
can still be answered in the chat, and its "no" deletes the relation as any answer does.
Dormancy hides what is not yet asked, and does not take back a question already put to the user.

When the bar falls back, it wakes unchanged. The boundary is `Decide`'s: a relation exactly at the
bar would be stored today, so it is awake. Spreading activation needs no filter: it travels only
the edges the same night's `connect` stored (§6 item 6), each at or above its type's bar, and the
learn pass that can raise a bar runs last. `strengthen` and `connect`'s exclusion of
already-related pairs still read dormant relations. Strength is not what makes a relation
dormant, and a pair once judged is not judged again.

**Confirming or deleting a relation from the graph is the confirm and reject above, unchanged**:
the same code the chat answer to a relation question runs, so the raise, the
`relation_confirm`/`relation_reject` signal and I10's signal-before-delete cannot differ between
the two surfaces. Confirm is offered only on a relation in the band a confirm raises it out of,
below its type's resolved `min_confidence_to_surface` (`internal/core/relation.Confirmable`;
one stored before its type's thresholds rose counts too, and so does a `NaN`); one at or above
it is already asserted and offers only the delete. Only a relation the graph draws can be curated: one with an end that is not live
is refused and nothing is written (I02). A question still queued or asked about that relation is
closed with the user's answer, so the digest never asks what was already settled. Its
`decision_log` row is in §11.

## 5. Capture

Synchronous pipeline on receiving a message (from any channel or the UI):

A Telegram bot command is not a message, and never enters this pipeline. The channel answers
it itself, without the model: `/start` with a short greeting, any other command by saying it is
not one Nooma knows. Both are in the sender's Telegram `language_code` when it is one Nooma
speaks, and in Spanish otherwise. Read by classify, a bare `/start` came back `out_of_scope`
with no language, and the bot's first words were "That is not something I can do.".
A command is answered once. Behind an earlier message that capture has not confirmed, the
cursor stays put and Telegram delivers the command again on every poll, so the channel
remembers the commands it answered until the cursor passes them. The cursor and that memory
live in the process, as the cursor always has: after a restart, Telegram delivers again every
update the cursor had not passed, so such a command is greeted once more.

**A Telegram voice note is read exactly as typed text** (I58,
[ADR-0062](adr/0062-a-voice-note-is-read-as-its-transcript.md)). The allow-list runs first, so a
stranger's audio is never fetched. The channel downloads the note into memory, the
`audio_transcription` task transcribes it, and the audio is dropped: it is never written to the
vault or to disk. The trimmed transcript enters this pipeline as the message's text, on the same
path, as the same conversation turn, with the same reply. The reply leads with what was heard
("Entendí: «…»") only when the reading did nothing the user can see acted on and the transcript explains an odd
answer: an `out_of_scope` outcome, an `asked` one, or a which-timer question
([ADR-0066](adr/0066-a-chat-voice-note-is-not-echoed.md); a `conversed` outcome is answered
with no echo). That choice is made over the
typed outcome, never the reply's words. A voice capture writes one `capture.voice.transcribed`
row naming its outcome and unit, because `conversation_turns` has no column for where a turn
came from. The channel answers a note itself, in the sender's language, and captures nothing,
when no transcription task is bound, when the note is longer than `max_voice_seconds` or larger
than `max_voice_bytes`, or when it is not heard: an error, a timeout, an empty transcript. Like a
command, it is answered once.

1. **classify** (LLM, a single call): returns `type` + `normalized_content` +
   `structured_data` + initial weight/λ + fields resolving pending answers +
   prospection's two capture fields, `interrupt_level` (0-1, §7's push/digest split) and
   `recurrence_rule` (`yearly | monthly | daily | weekly`, §7's recurrence, decoded rather than left inside
   `structured_data`; the prompt requires a recurring reminder to carry its first occurrence
   beside the rule, at the time of day named: "todos los días a las 9pm" with the rule alone
   armed nothing; a time of day named for a task or an event is a full timestamp, never a
   bare date: "mañana a las 9" read as a bare date rang at 09:00, not before it), plus `language` (§5's own bullet below). Classification
   taxonomy: `task | mental_load | event | knowledge | procedural | emotional | chitchat |
   out_of_scope | recall | correction | timer | recurring_reminder | list`.
   - `recall`, `knowledge` and `correction` are separated by **what the message does, not
     what it is about**: `recall` asks for something already held, `knowledge` tells a fact to
     keep, `correction` alters something captured earlier. The distinction is load-bearing
     rather than cosmetic — a `recall` persists no unit, so classifying a question as
     `knowledge` files the question away instead of answering it, and the user never gets an
     answer. Symmetrically, an imperative that moves an existing thing ("move the renewal to
     the 20th") is a `correction`, not a new `task`. The prompt states all three, because a
     bare vocabulary list lets a model match the topic word instead of the act.
   - **A `recall` carries its scope as typed fields** (`recall_scope`,
     [ADR-0048](adr/0048-recall-reads-a-scope.md), Proposed): `terms`, the topic asked about
     as single words a note about it may use, in the message's own language — the word, its
     synonyms, each in singular and plural ("lo del dentista" is `dentista`, `dentistas`,
     `odontólogo`, `odontóloga`; the client: "si digo dentista, que sepa que es odontólogo
     también") — with no question or time words, and `window`, a span `from` inclusive `to`
     exclusive, `on` either `told` (the unit's `created_at`: "¿qué te conté ayer?") or `when`
     (its `event_at`, else its `due_at`: "¿qué tengo el viernes?"). Either part is left out
     when the question does not name it. What the user *has* starts now: "¿qué tengo esta
     semana?" is from the current instant to the Monday that starts next week. A follow-up
     ("¿y anteayer?") keeps the question it follows. The model reads the scope and writes the
     synonyms; the code filters on it (step 2) and expands no word (ADR-0033): there is no Go
     list of words for "ayer", "esta semana" or "odontólogo". Searched as raw text, "¿y
     anteayer?" carried no time and found nothing, and "lo del oculista" matched every
     appointment.
   - `event` and `task` are separated by **how the message is dated**: something that happens
     at a set day or time (an appointment, a meeting, the dentist) is an `event` with its instant
     in `event_at`; something to get done, by a deadline if one is named, is a `task` with that
     deadline in `due_at`. The distinction carries the reminder: §7 arms an `event` and never a
     `task`, so "dentista el viernes a las 10" captured as a `task` was stored with no reminder.
     The prompt states both, because defining the two date fields without saying which type
     each belongs to left the model choosing on the word "dentista" alone.
   - **Decoding records whether `event_at` and `due_at` were written as a bare date**
     (`YYYY-MM-DD`): `Classification.EventAtDayOnly` and `DueAtDayOnly`. This is the shape of the
     wire value, never inferred from a midnight, so a timestamp at midnight is a named time and a
     bare date on a day whose midnight a DST change skips is still a bare date
     ([ADR-0031](adr/0031-reminders-the-user-asks-for.md)).
   - **The model reads whether a message is about a reminder; the code acts**
     ([ADR-0033](adr/0033-the-model-understands-the-code-acts.md)). The same call returns four
     optional reminder fields, each degrading alone (I14) to nil, which the brain reads as no
     reminder action: `remind_request` (a JSON bool or null; anything else degrades),
     `reminder_intent` (`none | stop | keep`), `question_answer` (`none | when | no | choice`)
     with `choice_number`, and `reminder_target`. The last two are positions, 1 to
     `max_reminder_choices`, in a numbered list the code built and put in the prompt, or
     `unclear` for `reminder_target`; a position outside 1 to `max_reminder_choices` degrades;
     an explicit `null` is an absent field, not a loss. A `when` answer carries the instant it
     gives in `due_at`, or `event_at` for an event, a day alone as a bare date: the prompt says
     so, because a day left only in `normalized_content` arms nothing. Core holds no phrase list: the prompt
     explains the fields with examples in both languages, shows the open reminder question and
     the numbered list only when there is one, says when no question is open that
     `question_answer` is none (an answer with no question open is never acted on),
     and carries the fields on the correction path
     too, so an explicit-referent stop is read there. The prompt describes all three question
     kinds (`remind_when`, `which_reminder`, `undo`). Every recording of the reminder phrasing
     set is hashed against the prompt it was made with (`prompt_sha256`), so a change to the
     prompt's text sends the whole set back to be recorded.
   - **A chat message is read in its recent conversation**
     ([ADR-0036](adr/0036-a-chat-message-is-read-in-its-conversation.md),
     [ADR-0041](adr/0041-the-chat-is-stored-and-read-by-its-last-turns.md)). Every turn of a chat
     is stored in the vault (`conversation_turns`), append-only: what the user wrote, what Nooma
     answered, and what it pushed (a reminder, a check-in, the digest), each with the units it
     concerned. A chat message is read in the chat's last `conversation_context_turns` turns,
     whatever their age: the bound is a count, never a time, so the morning digest is still shown
     to a reply at noon, and a restart forgets nothing. Nothing is pruned; the read takes the
     last turns. A turn that cannot be stored or read is warned about and the message is read
     without it, never failing what was already said. When the turns name more live units than
     there are letters, the ones the newest turns name are lettered, so the exchange a follow-up
     answers can always be bound. The prompt shows the
     turns, oldest first, each at the local time it was said, in the user's zone
     (`Tue 2026-10-20 07:00`, [ADR-0042](adr/0042-a-turn-shows-when-it-was-said.md)), so the model
     judges how stale a turn is, each clipped to `max_turn_runes` and tagged with the letter of every item
     it concerns, then the items as they stand now (text, `event_at`, `due_at`, title), lettered
     from `A` in the order they first appear. Three optional fields
     come back, each degrading alone (I14): `referent`, the letter of the listed item the message
     is about, or `unclear`: the item a `correction` changes, the item a `remind_request: true`
     asks to be reminded of, and, beside a check-in answer other than `snooze` of any type, the
     item said to be done ([ADR-0040](adr/0040-a-done-follow-up-closes-the-task.md)) or the
     pushed item whose check-in it answers
     ([ADR-0044](adr/0044-a-chat-answer-names-the-item-it-is-about.md)). Beside the not-yet
     guidance the check-in section says so outright, since it also says an answer names the
     pushed turn's item: a not-yet ("todavía no") never names an item, even when the
     conversation shows the one it puts off — with the timer definition in the prompt, "no,
     todavía no" after a digest named its task in 2 of 4 runs; `clarifying_question`, beside `unclear`, the question
     the model writes in the message's language, and in the user's own variety and register of
     it (voseo for voseo: the prompt asks it, no code picks it,
     [ADR-0033](adr/0033-the-model-understands-the-code-acts.md)), to ask which item the user means
     (one line, at most `max_turn_runes`); and `reminder_leads_add`, beside a referent and
     `reminder_leads_minutes`, true when the message adds those leads to the item's reminders
     rather than naming them all (step 4, [ADR-0045](adr/0045-a-message-names-its-own-leads.md)).
     `reminder_leads_minutes` itself is a reminder field of every prompt, chat or none: every lead
     the message asks to be reminded at, in whole positive minutes before what it tells (§7,
     ADR-0045), and beside a referent before that listed item (step 4, ADR-0038). A done that
     could be about more than one listed item and does not say which answers `unclear` with the
     question, still with `task_checkin_outcome: done`, so Nooma asks; and a message that only
     names leads, nothing saying they come in addition, replaces them (ADR-0045). Letters, not numbers, so a bare "2" never reads as an item. The
     prompt says by meaning what is not a correction: a message that tells something new, asks,
     or only answers something Nooma said other than its question about which item is meant,
     even about the same subject as a listed item, and a short reply to a reminder, check-in or
     nudge Nooma pushed that only says it is done, agrees or declines, to which the check-in and
     nudge rules still apply; one that says a listed item is done also names it in `referent`.
     **A message answers the latest exchange it follows** (ADR-0044): a short reply naming no
     item is about the item of the newest turns, and answers a pushed check-in only while that
     push is the latest exchange; a message that only asks to be reminded asks it of the item it
     follows. With a push earlier that morning, "recordámelo" right after a new task was read as
     the push's answer, while the check-in section said the open check-in was not shown; beside a
     chat it now says what Nooma asked is a pushed turn, and an answer names that turn's item.
     **The answer to Nooma's which-item question has one home**, the Follow-ups section:
     one that confirms or names a listed item is a `correction` with that referent and the change
     the question was about, or, when that message said the item is done, `chitchat` with that
     referent and `task_checkin_outcome: done`; one that names none of them is `chitchat` with no
     referent, so it changes nothing and never reaches the recall gate; apart from that done,
     neither carries a check-in outcome. Every
     other section that could claim such a message (the types, the reminder fields, the check-in
     answers) carries one identical line pointing there and no rule of its own: three rounds of
     per-section clauses kept contradicting each other, and a structural test now keeps the
     answer defined in one place. **All of this is written only beside a chat**: a prompt with no
     conversation carries no Follow-ups section, no pointer and no follow-up field, and is
     byte for byte the prompt the reminder phrasing set was read with before this rule (with
     the follow-up text present, two nudge answers read no outcome). The code acts only on a
     `correction`, or on a `task_checkin_outcome: done` or a `remind_request: true` of any other
     type (`classify.ReadFollowUp`;
     a `correction` carrying done stays a correction): a letter it listed binds (step 4); `unclear`
     with a question asks; anything else, an unlisted letter included, is not a follow-up, and the
     message takes the path it took before.
   - **`title` is the short, date-free name a reminder says** (optional, in the message's
     language; spec R12). `classify.ResolveTitle` trims it and drops one that is blank, holds
     any non-graphic character (a control, a line or paragraph separator, a format character:
     U+2028, U+200B, U+202E…), exceeds `max_title_runes`, or holds an ISO date or an `HH:MM`; a dropped title degrades the field (I14) and the unit is then read by its content, or, if it
     carries an `event_at` or a `due_at`, said as something noted at that instant (§5 step 2, ADR-0065).
     Relative words ("mañana", "jueves", "3pm") are a known limit: catching them takes a word
     list, which core does not hold, so a prompt rule and the doctor measure cover them.
   - **A dated unit with no usable title is named** (ADR-0065). A capture with its own
     `event_at` or `due_at` that came back with no title (or one dropped above) asks the model
     once more, before anything is armed, with the `unit_title` task: the unit's content and
     language, under the same rule text as `title` (`classify.TitleRule`), answered as
     `{"title": ...}` and checked by `ResolveTitle` as ever. The title is written only where
     it is still `NULL` (`UnitRepo.NameIfUntitled`), so a title a correction or the user wrote
     meanwhile is never overwritten: that title stands, nothing is logged for the lost naming,
     and the capture's reminders are armed saying it. The unit's reminders are otherwise armed
     saying the title just written. A unit left untitled is named by the night (§6 item 8). It goes
     through the provider bound to `capture_processing`; it words no reply (I59), it names a
     stored field. A failure of the provider or an unusable answer (read leniently, as a
     capture's classification is: the title is salvaged from a truncated reply) leaves the unit
     untitled and the capture whole, and so does a failed title write (a store error in
     `NameIfUntitled`); an undated unit is not named here. The one failure that
     does not leave it whole: the title is written before its row, since only the write says
     whether this call won, so if the `decision_log` row (or the later rewrite of the
     reminder text, on either path; it is a no-op at capture) then fails, the title stays
     written and the error is returned to the caller rather than hidden.
     Each write is a `capture.title.named` row with `previous` null and the `next` title.
   - Injected context: active self-beliefs, local date with its weekday, local time and UTC
     offset, a calendar of the next `calendar_days` days starting today (to resolve "tomorrow",
     "on Friday"), the spans of this week and next, Monday to Sunday, computed from the clock
     (so "esta semana" is read off, not counted: asked on a Wednesday, the model ended the week
     on the Monday after next in two runs of three, ADR-0048), and for a chat message its recent conversation (above). No list of open check-ins: the model reads what an answer says, and
     the store decides what it answers (below); beside a chat, a push is one of its turns.
   - **A bare weekday is its next occurrence after today**; named on that same weekday it is
     next week's, seven days later ("el viernes" said on a Friday is the following Friday), and
     "today" ("hoy") is today. The prompt states this rule and gives the model the calendar to
     read the date off rather than the arithmetic to compute it: given only `2026-10-09`, a small
     model resolved "dentista el viernes a las 10" to Tuesday the 13th. The model still resolves
     the date — nothing in code checks that the weekday it names matches the date it answers.
   - One message can resolve a check-in **and** be a capture at the same time ("yes, I
     practiced yesterday" → `nudge_outcome: engaged` + a `knowledge` unit). These are
     orthogonal fields, not types: `nudge_outcome (engaged|declined)`,
     `relation_outcome (confirmed|rejected)`, `state_outcome (confirmed|denied)`,
     `task_checkin_outcome (done|snooze|drop)`, `list_op (append|delete|mark_done|remove)`,
     `person_ref_status (resolved|new|ambiguous)`. The prompt says what each
     `task_checkin_outcome` and `nudge_outcome` value means, never the words that trigger it:
     with the values only named, a real model read no outcome for a task done or put off or a
     nudge taken up, and the code resolves a check-in from the outcome alone. Saying a task is
     finished is `task_checkin_outcome: done`, never a stop, and is stated by that meaning with
     no example: an example farewell ("listo, nos vemos mañana") was read as done, the misread
     [ADR-0033](adr/0033-the-model-understands-the-code-acts.md) names. A stop is not also a
     check-in answer: it carries no `task_checkin_outcome` and no `nudge_outcome`. A message
     that only answers Nooma is `chitchat`: it stores no unit (the capture converses), and its
     answer travels in the outcome fields; a bare "listo" read as a `task` stored "La tarea
     está hecha" as a memory. With no reminder question open, a message that is only a short
     reply answers the check-in, and the prompt asks for the outcome it means. A short decline
     alone means not yet, `snooze` (the client's ruling): only an explicit refusal, to do the
     task or to be asked about it, is `drop` or `declined`. `snooze` leaves the check-in open,
     and a reading that closes nothing and snoozes (`classify.Snoozes`) is recorded against the
     newest open check-in as `capture.checkin.snoozed`, which the morning digest asks again
     (§7, "An open check-in closes"). A message that
     answers an open reminder question, or says whether two things are related, answers that
     and not a check-in: it carries no `task_checkin_outcome` and no `nudge_outcome`. A message
     that only closes the conversation, a goodbye or a thanks, answers no check-in either, even when
     it begins with a word that alone would.
   - **Which thing an outcome answers is resolved from the STORE, never from the model.** A
     check-in outcome closes the most recently delivered open check-in, by one mapping,
     `classify.ResolveCheckin`: `engaged` and `done` engage it, `declined` and `drop` decline
     it, `snooze` resolves nothing, and a reading with both fields is read by its
     `nudge_outcome`. The recorded-reading judge (`internal/reading`) compares a recording
     through the same function, so it measures the effect a reading has. A `relation_outcome`
     closes the most recently asked open relation question (§4). The classify prompt is never
     widened to inject open relation questions so the model can name an id: a model asked to
     pick one can pick a plausible wrong one, and for `relation_outcome: rejected` the wrong
     pick is a deleted relation — the only irreversible act in the vault. Where several are
     open, the choice and the count are both written to `decision_log`
     (`open_relation_questions: N`), so the audit trail shows a choice was made rather than
     implying there was only one. **An answer matching nothing open resolves nothing and,
     above all, deletes nothing.** Nor does one whose check-in the digest closed between the read
     and the write (§7): it is recorded as unmatched and the capture goes on. **Beside a chat,
     the check-in of the item named** (ADR-0044): a closing outcome closes only the open
     check-in of the unit its `referent` names among the letters shown, and one naming no item,
     or an item with no open check-in, closes nothing and is recorded as unmatched. A `snooze`
     that names a shown item puts off that item's check-in, or none when it has none; one
     naming no item puts off the newest, as read alone. The model names a letter the code listed,
     never an id: the binding ADR-0033 allows.
   - **The one exception is narrower than the rule, and is for reminders**
     ([ADR-0033](adr/0033-the-model-understands-the-code-acts.md)): the prompt may carry the
     reminder question Nooma has open and one numbered list of at most `max_reminder_choices`
     reminders, so the model can answer a **position** in a list the code built. It never names
     an id and never a relation. The code binds only on a position inside that list, an
     out-of-range or `unclear` one asks which, and a stop it binds is undoable and deletes
     nothing. **The answer to the which-question is not a stop**: with that question open, the
     prompt says Nooma asked it to learn which reminder a stop it already holds is about, and
     that the answer sets only `question_answer: choice` and `choice_number`. A stop is tied to
     the user's words, and the pending stop is what binds; for the same reason the stop
     candidates are shown with the rule that being listed is not a request to stop, so a bare
     "done" beside them stays a check-in answer. **One list per prompt**: an open
     `which_reminder` question carries its own, and the
     stop candidates are then left out, so a position means one thing. Both lists come from
     `classify.RenderReminderList`, the renderer of the question Nooma sends, so a position the
     model reads is a position the user saw. Each label is flattened to one line and
     clipped, so a unit's own line breaks and numbering cannot forge a position. The relation rule above is unchanged.
   - Robustness: a malformed field degrades to null (that resolution is ignored), it never
     brings down the whole classification. For `relation_outcome` this is load-bearing rather
     than merely tidy: an answer worded outside the vocabulary degrades to null and deletes
     nothing, instead of a near-miss being coerced into `rejected`.
   - **`normalized_content` is written in the message's own language, never translated**
     ([ADR-0024](adr/0024-the-vault-keeps-your-words.md)). Normalization cleans a message into a
     self-contained statement; it does not move it between languages.
     A date or time it resolved is written as `YYYY-MM-DD` and `HH:MM`, the one form a later
     correction of that date can find and rewrite (step 4).
     - **A vault holds what its owner wrote.** Without this rule the model rewrites into the
       language of the prompt, which is English — "recordame comprar cafe" was stored as
       "Record to buy coffee.", translated *and* mistranslated, since "recordame" is "remind
       me". A mistranslation is a corruption nothing downstream can detect, because no field
       records what the original said.
     - **It is also what recall compares against.** A unit's embedding is built from its
       content, while a recall query is embedded **raw** (I22 — same mechanism, same raw text,
       never `normalized_content`). Storing a translation therefore put every vector comparison
       across a language boundary, underneath ADR-0020's admission floor — the leg that decides
       whether an answer is given at all — and left the lexical leg matching words that are not
       in the stored text. Keeping the language is what makes query and content land in the same
       one.
     - **Mixed-language vaults are accepted, not solved.** Someone writing in two languages gets
       two regions of their own vault that recall each other poorly. That cost is smaller than
       the one it replaces: a translated store makes *every* recall cross-language, including
       for a person who only ever writes one.

   - **`language` is what the message was written in, and it decides how the answer is
     written** ([ADR-0022](adr/0022-reply-language.md)). Every other field on this list says
     what the message MEANT; this one says how to answer it.
     - **The vocabulary is the languages Nooma can speak, not the languages a person can
       write.** A fixed sentence exists in the binary or it does not, so a classification
       naming a language no sentence exists in is a value nothing can act on. Widening the
       list means writing the sentences first.
     - **The prompt asks for it always; the wire contract survives without it.** Those are two
       decisions and collapsing them into one word cost a live capture: listed among the
       optional fields, under "omit any that do not apply", a real model simply did not emit
       it and a message in Spanish came back answered in English. The instruction was fair for
       `event_at`, which genuinely does not apply to a greeting — but every message is written
       in *some* language, so the same framing asked the model to skip a field that always
       applies. It is asked for as a required field, and an absent value means "neither of
       these languages", never "I did not bother".
     - **Its absence still costs nothing downstream.** An absent or out-of-vocabulary language
       degrades to null like every other field (I14) and the answer renders in the fallback.
       That is not the posture `weight` takes, whose absence is a quality signal about the
       provider: a missing language is a sentence in English, and a missing weight is a unit
       that cannot be ranked. What keeps the two honest is §11 — the reading is written to the
       trail either way, so "the model said nothing" stays distinguishable from "the model
       said English".
     - **It follows the message, not a setting.** The person who writes in Spanish today and
       English tomorrow is answered in each, with nothing to configure and nothing to keep in
       sync. What Nooma says on its own initiative has no message to follow, so it follows the
       unit ([ADR-0032](adr/0032-a-reminder-says-what-is-true-now.md) point 5): capture stores
       the classification's language on the unit (`units.language`, empty as NULL, never changed
       by a correction; the migration backfills it from each unit's earliest `capture.classify`
       row). A pushed reminder speaks its unit's language; the digest (header, lines' frame,
       lateness note, relation question, re-asks) speaks the language the person **usually**
       writes in ([ADR-0035](adr/0035-nooma-speaks-first-in-the-usual-language.md)): the most
       frequent among the `usual_language_window` most recently created units that have one,
       archived or not, a tie going to the newest (`classify.UsualLanguage`, over the model's own
       per-capture reading; ADR-0033 rules out word lists). A unit that knows none speaks that
       usual language too, and none known at all, the fallback. A timer is not a unit and has no
       language of its own, so its ring, its generic nudge and its lateness note follow the usual
       language, as the digest does. Today speaks the
       digest's language, since it previews it.

   - **Two of the thirteen are not memory, and they route before anything is built**
     ([ADR-0021](adr/0021-conversation-boundary.md)) — `chitchat` and `out_of_scope`. Neither
     persists a unit, neither is embedded, neither reaches the relation judge, and each writes
     one `decision_log` row. What separates them is not whether something is kept — nothing is,
     either way — but whether Nooma still owes the person an answer.
     - A **`chitchat` is answered**, by a second model call on the `chat` task, and that
       model's sentence is the reply. The cost is stated rather than hidden: saying hello to
       Nooma spends a completion. The alternative is a fixed sentence, and a fixed sentence has
       to be written in *some* language — which is how a message written in Spanish came to be
       answered "Nothing to keep there.". A model answering the message it was handed answers
       in the language it was handed, and no locale setting has to exist anywhere for that to
       be true. The prompt also asks for the user's own variety of that language and the same
       register: "recordámelo" answered "¿Qué quieres que te recuerde?" was the right language
       in the wrong voice ([ADR-0044](adr/0044-a-chat-answer-names-the-item-it-is-about.md)'s
       context), and voseo is answered with voseo.
     - An **`out_of_scope` is refused**, in a fixed sentence, with no model call. The asymmetry
       is the entire reason the two are separated. The person asked for something Nooma does
       not do; a model handed that message writes a plausible sentence, and a plausible
       sentence about a capability nobody built is a promise — "I'll check the weather for
       you", from a system with no way to check the weather. A refusal cannot overpromise, and
       a refusal is what is true.
     - **A `chat` outage degrades to the refusal; it never fails the capture.** The product
       rule below governs this call exactly as it governs every other capture-time provider
       outage: the person is told Nooma cannot answer right now, and the outage is recorded in
       the trail. Nothing was going to be stored, so there is nothing for the outage to lose.
2. **hybrid recall**: top-K by vector similarity + top-K by FTS, fused. Same mechanism serves
   both answering a `recall` and finding connection candidates.
   - **Answering admits; searching for candidates does not** (ADR-0020). The two questions are
     different. "What might be related" wants a generous net, because a judge decides
     afterwards and a missed pair is a relation never considered. "What do I tell the reader"
     wants a floor, because there is no judge after it: whatever comes back is presented to a
     person as a fact. So the answering entrance keeps only what clears
     `recall_min_similarity`, and candidate search keeps everything both legs found.
   - **A recall answer is a sentence built by code** (ADR-0064, `phrase.Recall`, I59). It names
     each unit by its title, else (with no instant) its content, and when it is — its `event_at`, else its
     `due_at` — in the user's zone, with no hour for a day alone. Not the content alone: the
     content carries a resolved date as `YYYY-MM-DD`, the form a correction needs to find it
     (step 1), not the form a person reads. One unit with an instant is one sentence, in the
     past tense when that instant is behind now (a day alone, when its day is): "Tenés anotado
     turno con el oculista el jueves 26 de noviembre a las 8:30." / "You had “Dinner with Ana”
     yesterday at 21:00." A `due_at` is said as a due day: "Tenés anotado renovar el pasaporte
     para mañana." One with no instant quotes what is noted: "Tenés anotado: la clave del wifi
     es 1234." **A unit with an `event_at` or a `due_at` of its own and no title is never said
     by its content** ([ADR-0065](adr/0065-a-dated-unit-is-named.md), `phrase.ItemOf`): the
     content already carries the date, so saying both repeated it. It is said as something noted
     at that instant, with none of the unit's words: "Tenés algo anotado el jueves 26 de
     noviembre a las 8:30." / "You had something noted yesterday at 9:00."; in a list,
     "• Algo anotado, hoy a las 22:30" / "• Something noted, today at 22:30". A title-less unit
     with neither keeps its words. Several are a line with the count, then a bullet each with its
     day ("Tenés 3 cosas
     anotadas:" / "• Cena con Ana, el viernes 13 de noviembre a las 21:00"; a past due day reads
     "era para ayer" / "was due yesterday"). Nothing admitted is "No tengo nada anotado sobre
     eso." / "I don't have anything noted about that.", and never names a topic, an item or a
     count. Words that already end in `?`, `!` or a clipped `…` get no second period. Spanish
     lowers an item's first letter inside a sentence (after an opening `¿` or `¡`, the letter
     that follows it: `Acordate: ¿llamaste a mamá?`) unless its first word is an
     acronym or is written capitalised past the first word of the unit's title or of its content
     (each looked at on its own; a name the code cannot see, "Ana cumple", is lowered). English
     keeps the words as stored and quotes them in a one-item sentence that carries a day; an
     undated one is not quoted.
   - **A reply that carries a fact is built by code**
     ([ADR-0064](adr/0064-replies-are-built-by-code.md), superseding ADR-0061). No model words
     a recall answer, a push, the digest, a confirmation or a correction: the code that found
     the fact writes the sentence, so a reply cannot state a day, a time, a count or an item the
     vault does not hold. Days are said as a person says them (yesterday, today, tomorrow and
     the day after tomorrow by name; any other day by weekday, day and month, the year only when
     it is not now's), counted on the calendar in now's zone. A frame never guesses a gender:
     no article stands right before an item's own words. Tense follows the instant. The same
     facts give the same bytes. The timers' numbered list, the `out_of_scope` refusal, the bot
     commands, the voice-note answers and the texts a model already writes that carry no stored
     fact (the chitchat answer, a follow-up's clarifying question) stay as they are. A ringing
     timer is a fixed sentence too (§8). The surfaces move to this rule one at a time (the recall
     answer, the pushes and the timer ring have; the digest and confirmations follow); until one
     does, the fixed text this document gives for it is what is sent.
   - **The chat's answer is narrowed by its reading's scope** (step 1, ADR-0048, I45). A
     window and no terms is a list, not a search: the live units whose instant (`told`:
     `created_at`; `when`: `event_at`, else `due_at`) falls in it, in order of that instant, up
     to `recall_window_limit`. Terms narrow the answering ranking — the vector leg still embeds
     the raw message — to the units a term matches lexically (**the lexical leg admits beside
     terms**: a term the model wrote carries no function words, the reason it may not admit on
     a raw message, below), and a window then keeps what falls in it. Terms nothing in the
     ranking holds leave the ranking as it was: a word the model chose is not a reason to answer
     with nothing. With no scope, and on `POST /recall` and `/ui/units`, which have no reading,
     the answer is the one below unchanged (I22).
   - **On the answering path the vector admits and the lexical leg ranks.** Nearest is not the
     same as near enough: with one unit in a vault, every question is answered with that unit,
     and the shape of the failure changes rather than improving as the vault grows — five
     hundred units return a page of plausible things, confidently. The lexical leg cannot admit
     on its own there because tokenisation carries no stopword handling, so a query's function
     words match almost anything; it still ranks what the vector admitted. The cost is stated
     rather than hidden: a rare proper noun or code whose embedding is poor no longer surfaces
     on lexical evidence alone when answering. It still does when searching for candidates.
   - **One model per search.** Vector similarity is only defined between embeddings produced by
     the same model. A vault can hold two models at once while a reindex is in progress, so
     every vector search filters by model, and vectors from two models are never compared or
     fused. See [ADR-0003](adr/0003-embeddings.md),
     [ADR-0012](adr/0012-vector-proximity-search.md).
     - Mechanism (`internal/core/recall`): a `VectorQuery` names one model; a `VectorIndex`
       holds embeddings for exactly that one model. A vault holding two models therefore holds
       two `VectorIndex` values — never one index serving both — so there is no shared score
       for two different models' embeddings to be compared through.
     - **A unit holds one vector per model.** Embedding it under a new model keeps its vector
       under the old one, so the index of the model in use never shrinks while another is being
       filled ([ADR-0058](adr/0058-a-unit-holds-one-vector-per-model.md)).
     - **A unit without the configured model's vector is reachable only by its words.** That is
       a unit never embedded, or one embedded under another model before the configured one
       changed. Nothing hides it: `nooma serve` writes one `WARNING:` line at boot with how many
       live units lack the model's vector, and starts anyway; `nooma doctor` fails its coverage
       check with the count and the other models present
       ([ADR-0059](adr/0059-doctor-reads-the-vault-and-never-writes-it.md)). Doctor reads the
       vault read-only: it never migrates it or writes its database file (I55).
     - **`nooma reindex` closes the gap** (ADR-0058 point 4, I21). It embeds each live unit
       lacking the configured model's vector, once, from its content, and stores it beside the
       unit's other vectors; it then has nothing left to do. The work list is the data itself, so
       an interrupted run keeps what it wrote and the next one pays only for the rest. A unit the
       provider refuses is passed and retried by the next run; three refusals in a row stop the
       run; an answer under another model is never stored. It writes, so it takes the vault lock
       and refuses while `serve` runs; it says what it will embed and asks first (ADR-0003), and
       rebuilds the word index.
3. **dedup/relation judge** (LLM): against the recall candidates it decides
   `new | duplicate | related` — and if `related`, with what strength/confidence (subject to
   the thresholds in §4).
   - Robustness: a provider outage on this call degrades the capture rather than refusing
     it — the unit stays stored, no relations are evaluated for it, and the outage is recorded
     in the trail. The product rule below ("asking is the EXCEPTION") governs this the same way
     it governs every capture-time provider outage after step 1; step 1's own call is the one
     exception, since a failed classification leaves no unit to keep (§5.1, I31).
4. **corrections**: a `correction` edits the referenced unit in place and emits a learning
   signal with the correction.
   - **Which unit it edits.** A caller holding an identifier passes it, and that identifier
     wins — the UI and the API both have one. Chat has none: there a follow-up names its referent
     by a letter of the recent conversation (below), and otherwise the referent is resolved
     by running step 2's hybrid recall against the correction text and applying a gate over the
     **scored** candidates: with no candidate, or with the top two closer together than
     `correction_referent_margin`, the system asks instead of guessing. That is the product rule
     below rather than an exception to it — an ambiguous referent is exactly the ambiguity that
     blocks.
     - **A follow-up names its referent from the chat** (I40,
       [ADR-0036](adr/0036-a-chat-message-is-read-in-its-conversation.md)). On a chat message
       whose classification is a `correction` with a `referent` the prompt listed, that item is the
       referent, read again by id, exactly as if the caller had named it: the explicit path below,
       with the same call's fields as the patch, since the model was shown the item as it stands,
       which is what the correction prompt would have shown it. No recall runs, no unit is stored,
       no relation is judged, and the pre-image's `referent.source` is `conversation`. A
       `correction` with `referent: unclear` and a question stores nothing and answers with the
       model's question (`OutcomeAsked`, reason `referent_unclear`, one `correction.ambiguous` row
       naming the items shown). There is no pending-question state: the user's answer arrives with
       that exchange in the conversation and is read as an ordinary correction with a referent.
       Only a chat that names no listed item reaches the recall gate.
     - **A remind-me reminds of the item it names** (I40,
       [ADR-0043](adr/0043-a-remind-me-follow-up-reminds-of-the-item.md), ADR-0044). "recordámelo"
       right after a task binds that task as above, whatever the reading's type, and a bound reading with `remind_request: true` is
       not a correction: the unit is marked asked (`remind_me`) and armed as an asked capture is
       (ADR-0031), on the unit as it stands. No unit is stored and nothing else on it is
       rewritten. Only the asked reminder is armed, so an event's own leads are never armed twice,
       and one already armed at the same instant is not armed again. The answer names every
       ring the item has once the asked one is armed, as a capture's does ("Te aviso ese día a
       las 9:00."; "Te aviso unas horas antes y 15 minutos antes.", ADR-0044); an item with no date, or
       one too close for the asked reminder while an own lead would still fit, is still marked
       asked, and the
       answer says no reminder was set and why, with a `capture.arm.refused` row. **A recurring
       reminder already reminds of itself**: an item with a live recurring trigger is not armed
       again, since its `event_at` is the anchor it repeats from, not an instant to remind before
       (read as one, the live "recordame eso" after the nightly pills push of 2026-11-10 was refused
       as past). It is marked asked, its trigger is left as it is, no row is written, and the
       answer names its rule, at its occurrence's clock, and when it actually rings next
       (`prospection.QuietHours.NextRing`, by the due scan's own verdict in the user's night): the
       trigger's instant while it is ahead; quiet end when the night holds it; now when it is
       due and no pass has sent it yet; its next occurrence when it will lapse. Never a past
       instant ("Eso ya te lo recuerdo todos los días a las 21:30; el próximo aviso es hoy a las
       21:30."; at 6:00, "… el próximo aviso es mañana a las 7:00."). A one-off item
       whose instant has passed is still refused as above. A remind-me
       whose reading names a new instant for the item ("es a las 11, recordámelo";
       `correction.MovesDate`: an echoed instant is none, and so is a bare date on the item's own
       local day, the day the model restates beside "recordámelo", ADR-0044) moves it first, through the correction
       path above, and then arms the asked reminder on the moved unit; the answer names the move
       and every ring ("Listo, lo pasé para el martes 20 de octubre a las 11:00. Te aviso unas horas antes y 15
       minutos antes."). A correction that asks
       instead arms nothing. Text alone is not a change here: the reading restates its item.
       Leads win: a reading carrying `reminder_leads_minutes` ("avisame 2 horas antes") takes
       the correction path and sets the event's own leads, and a `remind_request` beside it is
       ignored. Leads bind like a remind-me (`classify.ReadFollowUp`,
       [ADR-0046](adr/0046-a-done-follow-up-closes-the-event-too.md)): beside a listed letter
       they name their item whatever the reading's type, so one read as an `event` sets the
       item's leads and never stores a second unit.
     - **A done closes the task or event it names** (I42,
       [ADR-0040](adr/0040-a-done-follow-up-closes-the-task.md),
       [ADR-0046](adr/0046-a-done-follow-up-closes-the-event-too.md); the client's ruling of
       2026-10-19). "ya lo hice" after the digest named a task, or "listo, ya fui" after an
       event told or pushed, binds that item as above (beside a chat the prompt's done covers
       a task finished and a listed event that already took place), and when it is a `task` or
       an `event` still `pool` whose reminders recur on no rule
       (`prospection.DoneCloses`) it is closed: `pool → archived`, the only finished state the
       status vocabulary has (§1; nothing is deleted), its armed reminders expired, so an event
       that happened rings no more, its open check-ins answered `engaged`, as a check-in `done`
       answers one, and one `capture.task.closed` row, or `capture.event.closed` for an event,
       change-shaped (`status` before and after, the reminders and check-ins it took with it).
       An archived item is no longer live, so no digest names it and no later prompt letters
       it. The reply names it (`Listo, saqué «Renovar el pasaporte».`; `Done, I closed "Renew
       the passport".`; `phrase` `Closed`), for an event too, and names no ring. Any other
       item, a recurring one included (a done of one occurrence does not end the series),
       takes the path it took before: its open check-in, if any, is answered from the store. **Never a false
       confirmation**: a chat message read as a `chitchat` done that answered no check-in, with
       turns shown or read alone (a chat with no turns letters nothing), closed nothing, and says
       so (`No encontré nada pendiente para cerrar.`; `I found nothing open to close.`; `phrase`
       `NothingClosed`) instead of the chat model's own words; so does an item that left the pool between the prompt and the
       write. A capture from the UI or the API is no chat answer: its done keeps the chitchat's
       reply.
     - **An identifier also settles *whether* the message is a correction.** A capture that
       arrives naming its referent is a correction of that unit whatever `type` the
       classification gives the text: it persists no unit, arms nothing of its own (only the
       referent's reminder follows its corrected date, below), judges no relation and
       resolves no check-in. Classification still runs, for the corrected value, and it runs
       **against the unit**: the unit is read first (an unknown id fails before any model call)
       and the prompt carries its current text, quoted on one line, and its `event_at` and
       `due_at` in the user's frame (I30, below). It is read again once the model answers, so
       the pre-image and the rewritten text are those of the unit the edit lands on. Step 1 tells
       the types apart by what the message does, and a caller that names a unit has already
       said what it does — read standalone, "it is today, Friday the 9th, at 10" is an `event`,
       and a unit page's correction form that let the model decide turned it into a second
       unit with its own trigger while the unit being looked at stayed as it was (I28).
       The exception is a text that carries no change at all: when the model reads it as a
       question (`recall`), a remark (`chitchat`), a refusal (`out_of_scope`) or a `timer` — the
       kinds that are neither memory nor a correction — nothing is written to the unit and the
       system asks, with the same `correction.ambiguous` row any other ask writes. Without that,
       "when is this?" typed into a unit's correction form would take the content fallback below
       and replace the unit's body with the question. A classification whose `type` is missing
       or outside the taxonomy (§5.1 degrades it to none) asks the same way: nothing says that
       text is a change at all.
     - The margin is a **ratio** between the top two scores, not a difference between them. RRF
       compresses: at `k = 60` a candidate ranked first on both legs scores `2/61` and one
       ranked second on both scores `2/62`, so 0.0005 separates a near-tie — while a candidate
       present on only one leg scores `1/61`, half the first one. An absolute gap would mean
       something different depending on how many legs contributed; a ratio does not.
     - The boundary is **inclusive**: "closer together than `correction_referent_margin`" is a
       strict inequality on the *ask* side only, so a ratio exactly equal to the margin picks,
       not asks. Only the top two scored candidates ever participate — a third or later
       candidate never changes the answer.
     - The gate runs over the **live** candidates, after archived/superseded units are dropped
       from the recall result — never before. A ratio computed before that filter would gate
       the surviving top candidate against a score that belonged to a unit nobody can correct,
       and the failure is invisible: the gate just picks differently.
     - The gate is a pure function of the scored candidates: no LLM, no I/O, no clock. It
       therefore needs `internal/core/recall` to expose a fusion that keeps its scores instead
       of only its ranked identifiers.
   - **The classification has to carry the corrected value, and the prompt has to ask for it.**
     Everything below turns on whether the classification resolved a date, so a correction that
     comes back with only `normalized_content` silently takes the content branch and leaves the
     date it was correcting untouched — the worst outcome available, since it overwrites the
     unit's body *and* fixes nothing. Observed against a live model on 2026-08-04: asked to
     classify "no, the dentist is on the 15th, not the 14th", it returned no `event_at` at all,
     reasoning that a correction is not an event. §5's prompt therefore states plainly that a
     correction carries the corrected **value** rather than a description of the change, that a
     corrected date belongs in `event_at`/`due_at` resolved against the local date, and that a
     correction still answers every required field like any other type — that last clause is not
     decoration: without it the model traded the required fields away for the date.
   - **Which field it corrects.** A correction corrects **exactly one** field of the referent
     unit, never more (but for the date-and-text case below): `event_at` if the classification resolved it and not `due_at`; `due_at` if
     it resolved that and not `event_at`; `content` only when **neither** date resolved, as the
     no-date fallback. Dates win over content whenever either is present — writing `event_at`
     or `due_at` from the classification's own fields of the same name requires no inference,
     while writing `content` from `normalized_content` requires inferring that the model's
     normalization of the correction *utterance* is the referent's new *body*, licensed only
     when there is nothing else to write — and only while that content keeps the unit's
     stated instant (I30, below). **Two dated fields present, or neither a date nor
     content, is an ask**, the same ask-shaped result an ambiguous referent already produces —
     ambiguity over *what* to write is exactly the ambiguity the product rule below blocks on,
     the same way ambiguity over *which* unit is.
     **A date equal to the unit's current value is an echo, not a new date** (I30), and so is a
     bare date on its current local day, read in the user's frame, not the store's UTC: the
     correction prompt shows the model the unit's instants, so a text-only correction can come
     back with them repeated. An echo yields to content that differs from the body and still
     states the instant the unit keeps — that content is the edit — and otherwise stands as a
     same-date correction, which changes nothing in the unit and is how repeating a correction
     repairs a reminder (below). A new date beside an echo of the other column is that new date
     alone, not two dated fields. **A correction that changes nothing is not recorded as one**:
     an edit whose value the unit already holds (read again as the edit lands) writes no
     `correction.applied` row and no learning signal, and the answer says nothing changed; only
     the reminder step still runs, so the repair above works.
     **The answer names what changed** (I40). A correction that moves `event_at` or `due_at`
     answers with the instant it moved to, named as the capture reply names it ("Listo, lo pasé
     para el martes 20 de octubre a las 11:00."; a day alone without a clock); one that sets the event's leads (below)
     names the reminders then armed, as the user said them ("Te aviso 1 hora antes."), or that
     none is left before the event; one that changes only the wording or the title answers a
     bare confirmation ("Listo, lo corregí."), which claims no time and no reminder, and one
     that finds the unit already saying it, "Ya decía eso, así que no cambié nada.". All of
     it is built by code from the correction's facts (§5 step 2, ADR-0064); a day is said as
     the capture reply says it, and a clock as `phrase.Clock` does.
     **A moved or newly armed asked reminder says when it now rings.** When the correction
     of an asked unit's instant (§5 step 4) leaves it reminders, the answer adds, after the
     move, a sentence naming them, built from the plans `prospection.FollowAsked` (or
     `FirstAsked`) decided, never from a re-derived instant. An asked **task** has the one
     asked reminder, said as when it rings ("Listo, lo pasé para hoy a las 12:30. Te aviso a
     las 12:15."; "Done, I moved it to today at 12:30. I'll remind you at 12:15."): the hour
     alone on the day it is said, the day and hour on another ("Te aviso mañana a las 10:45."),
     a day alone at its date-only hour ("Te aviso el viernes 23 de octubre a las 9:00."), and
     "ahora mismo" / "right away" for the first arming of a refused request, armed at once
     (`phrase.Set.RingsAt`). An asked **event** has its leads beside the asked one, and the
     answer names every ring it now has, once, as the capture reply names them ("Te aviso el
     día anterior, unas horas antes y 15 minutos antes."; a day alone, "el día anterior y ese
     día a las 9:00"), leads the message named as it named them ("Te aviso 15 minutos
     antes."): that sentence is also the one that names the reminders of a correction that
     sets the event's leads (below), so a move that sets them says its rings once.
     **A correction that leaves an asked unit no reminder says so** (client ruling of
     2026-12-03). When the instant it moved to is already past, or every lead is behind with
     nothing to ring at once (a correction of a unit that had a reminder never does; only the first
     correction of one that never had any can, I29), the old reminder is not cancelled in
     silence: the answer adds, after the move, that Nooma can no longer remind, with a reason
     (`Ring.None` carries it), whether the unit is a task or an event: "Listo, lo pasé para
     hoy a las 10:30. Ya no te puedo avisar: esa hora ya pasó."; "Done, I moved it to today
     at 10:51. I can't remind you anymore: too little time is left before it."
     (`phrase.Set.NoRingLeft`). The reasons are the capture's for a time passed
     (`RefusalPast`) and for one too close (`RefusalTooLate`); every lead behind reads as
     "too close", which also covers a unit with hours left whose asked lead (`remind_me_lead`,
     configurable) is longer than the time left. **A day alone has no clock time to be short
     of**, so when it is corrected to today after its date-only hour, whichever reason the plan
     carries (in the last minutes of the day, the at-once margin, `at_once_margin_minutes`
     (§13), gives a different one), the reason is that hour: "Ya no te puedo avisar: el aviso de hoy era a las
     9:00."; "I can't remind you anymore: today's reminder was at 9:00." (the hour is the
     configured date-only hour, `phrase.Set.DayRingBehind`). Only today's is ever said: a day
     already over is past, and a later day's hour is still ahead. A day alone moved to a day
     already over says "esa hora ya pasó", the capture's wording.
     A unit that never had a reminder at any status (a request refused, then corrected to
     another time that does not work) is not told "anymore": "No te puedo avisar: esa hora ya
     pasó."; "I can't remind you: that time has already passed." (`NoRingYet`, `Ring.Never`).
     There is no night reason: an asked ring is exempt from the night. A unit nobody asked
     about, and a moved asked **recurring** reminder (it rings at the instant named, and its
     plan is not an asked one) say nothing of a reminder; a remind-me that moves the item names
     its rings, or why none was set, as ADR-0043 says and never this sentence beside them. A
     reply never says both a ring and that there is none, whichever order its cases are read in.
     **A follow-up can set the event's own reminder leads** (I40,
     [ADR-0038](adr/0038-an-event-can-carry-its-own-reminder-leads.md)). Beside a chat
     `referent`, the classification may carry `reminder_leads_minutes`: every lead the message
     asks for, in whole minutes before the item ("avisame solo 1 hora antes" is `[60]`). It is
     an edit of its own, `reminder_leads` (`UnitRepo.UpdateReminderLeads`, listed in the
     pre-image like any other; a unit that followed the preferences shows `null`). Alone it is
     the whole plan: the model's text is not taken as the body and the title is neither written
     nor cleared. Beside a new date it travels with the date. It applies only to an `event` whose
     `event_at`, after the correction, has a time of day, with leads §7 accepts for the
     preference; otherwise **nothing is written** and the answer says the reminders were not
     changed (`OutcomeAsked`, reason `leads_not_set`, one `correction.ambiguous` row). The
     armed set is then re-planned at those leads, as a moved date re-plans it (below). The field
     is in every prompt, so a correction that names its unit (a unit page, `POST /capture`'s
     `unit_id`) sets them the same way. **A lead can
     be added** (I44, [ADR-0045](adr/0045-a-message-names-its-own-leads.md)): with
     `reminder_leads_add` true ("también 1 hora antes"), the leads read are joined to the item's
     current ones (its own, else every lead its armed one-shot reminders serve), each once, the
     furthest first (`prospection.AddEventLeads`), before the plan is made, and the result is the
     edit above. An asked ring is not one of them: a unit the user asked to be reminded of
     keeps its asked ring, asked and exempt from the night, beside its leads, through every
     correction that re-plans it (`prospection.FollowAsked`). A unit with a live recurring
     trigger stays recurring, asked or not: that trigger is re-anchored by its rule at the
     corrected instant, as `Follow` does, never planned as a one-shot's leads. The model decides add or replace; the code holds no word for either. Absent or
     degraded, the leads replace.
     **The title follows the body** (spec R12). Beside the edits above the plan may carry a
     `title` edit (`correction.FieldTitle`, written by `UnitRepo.UpdateTitle`, listed in
     `fields` with `previous` and `next` like any other). A valid title the model answered for
     the unit it was shown, when it differs from the unit's, is written. **Otherwise a plan that
     really changes the unit (a moved date, or a rewritten body) clears the title** (`next` is
     `null`): it names a day or a body that is gone. A unit that is still dated is then named
     afresh against its new body, as at capture (ADR-0065): a `correction.title.named` row
     (`previous` null, `next` the title), the same write that never overwrites, and the text of
     its armed reminders follows it; if that fails the title stays cleared and the unit is said by
     what it has: as something noted at its new date while it carries a date of its own (ADR-0065
     point 5), by its content only when it carries none. That covers a date-only edit with no fresh title, and the
     chat path, where the referent is found after the model answered: a title it wrote names the
     utterance and is never taken. A title equal to the unit's, a unit with none, and a
     correction that changes nothing (a date the unit already holds) write and clear nothing.
     The text an armed reminder falls back to follows what the unit says, whether or not a date
     moved: a wording or title change rewrites the text of each armed reminder of the unit,
     whatever its type, that does not say what the unit says now (a recurring reminder's unit is
     an event, and an asked task's reminder hangs off a task), recorded first as a
     `correction.reminder.moved` row whose only field is `action_text`. It never changes when the
     reminder fires, and a row is compared with the unit's text *now*, not with what it said
     before, so a correction the unit already holds repairs a row a failed step left stale. A
     reminder moved with a date takes the unit's text now by the same rule. The rewrite that
     follows Nooma naming a unit is not a correction's: it is a
     `correction.title.reminder_retexted` row (`capture.title.reminder_retexted` at capture,
     where naming precedes arming and none exists to rewrite;
     `consolidate.title.reminder_retexted` at night), with the same single `action_text` field
     and the same order, so /ui/activity says Nooma named the entry, never "Reminder moved".
     **New text beside a new date is both edits** (I30). When the correction changes what the
     unit says and when it happens at once, and the model — shown the unit — returns text that
     differs from the body, states the new instant (its `YYYY-MM-DD` date and the `HH:MM`
     anchored to it, in the user's zone) and no longer states the previous one, the plan is the
     date and that text, in one `correction.applied` row; the body is not rewritten from the old
     one. Text that does not state the new instant yields to the date, which carries the old
     body as below. On the chat path, and when the unit changed while the model answered, the
     text was never written against this unit and is not taken.
   - **A correction is a patch, not a replacement** (I30). It changes only what it speaks about
     and keeps the rest of the unit; a correction that names only a new time never drops the
     unit's subject. Two halves, because the model and the code each own one:
     - **The model sees what it patches.** With a named referent, step 1's prompt carries the
       unit as it stands and says that `normalized_content` is the unit's *whole* corrected text,
       never the message alone, and that a changed day or time comes back as the complete
       instant in `event_at`/`due_at` — the current date kept when only the time changes, the
       current time kept when only the date changes. Without it, "Es a las 8am" against "Tengo un
       vuelo el 2026-10-11 a las 09:00." names no date, so the model could only answer with
       content: observed on 2026-10-10 against a live model, the body became "Es a las 08:00."
       while `event_at` stayed at 09:00. With it, the time comes back as `event_at`, and the
       text follows the date below.
       An instant that is the first moment of its local day (a day with no time) is shown as the
       bare `YYYY-MM-DD`, never as a midnight the model would be told to keep, and a changed day
       comes back as a bare date. The unit's current `title` is shown too, and a message that
       moves the day or the time is asked for a fresh date-free one (spec R12).
     - **Content may not lose the instant the unit keeps.** On the content fallback, new content
       must still state the date token the body states for the unit's `event_at` or `due_at`,
       and the `HH:MM` anchored to it where the body anchors one (in the frames the text rule
       below tries). Otherwise the system asks (`content_loses_date`) rather than writing: content
       without the date is the utterance standing in for the unit, and content naming another
       time leaves the body and the column — and the reminder — disagreeing. A body that never
       stated its instant in that form constrains nothing. This guard is the only defence on the
       chat path, whose referent is resolved after classification and so is not in the prompt.
   - **What a corrected date carries with it** (I29). The body and the reminder were derived
     from the date, so they follow it; a corrected unit never states or reminds of a date it no
     longer has.
     - **The text.** Step 1 asks `normalized_content` to write a date it resolved as
       `YYYY-MM-DD` and a time as `HH:MM`. When a correction moves `event_at` or `due_at`, the
       body's statement of the previous instant is rewritten to the new one, and the body becomes
       a second field of the same `correction.applied` row. **Only the stated instant is
       rewritten**: a date token, and the time token that follows it in the same phrase ("T", a
       space, " at ", " a las ", " a la "). A time with no date before it ("gym daily at 10:00") is never
       touched, nor a range ("10:00-11:00"), nor anything inside a URL or query value, nor a
       date glued inside a word or file name ("minutes-2026-10-16.pdf", "2026-10-16-17": a
       letter, digit, `-` or `_` before it, or a digit, `-`, `_`, a letter (except "T" and a
       digit, a timestamp) or `.` plus a letter or digit after it). A trailing `?`, `#` or `&` is punctuation, not a URL: it marks a URL only
       when something follows it inside a word that also holds `/` or `=`. This is
       not the content fallback above: it rewrites a value the system itself resolved, in the
       form it asked for, and needs no model. Which frame the body was written in is not stored,
       so the user's zone is tried before UTC. **A body with no date token for the previous
       instant** ("on the 14th", "el viernes", or a time alone) stays as written — the residual
       of not inferring. An earlier revision accepted a stale body outright; that cost is now
       paid only for wording capture was not asked to produce.
     - **The reminder.** When the corrected field is an `event` unit's `event_at` or its own
       leads, the unit ends with exactly the armed triggers a fresh capture of its date at its
       leads arms (§7 "Lead time") —
       decided by `internal/core/prospection.Follow`, which calls the very functions `Arm` does,
       leads and pull-to-now included ([ADR-0029](adr/0029-event-reminders-follow-the-users-leads.md)).
       Armed triggers are carried onto the new reminders in firing order and moved (their
       `fire_at`, their payload as a fresh arming writes it, their text (what the unit says now: its
       title, else its body with the date moved as above), and a recurring one's anchor, so it stays recurring); a reminder with no armed trigger left to carry is
       created; any further armed trigger expires. **A correction never rings at once**: a
       correction is the user telling Nooma about the event, so its own day is the told day and,
       as at capture, no reminder nobody asked for goes out at that moment (§7 "Lead time",
       ADR-0039, [ADR-0047](adr/0047-nothing-unasked-rings-at-once-on-the-told-day.md)). When
       every lead of the new instant is behind, an armed reminder is not pulled to now: an event
       on a later day gets the one reminder on its own day, and one today gets none, its armed
       reminders expiring with the reason that nothing rings at that moment. One already due
       keeps its instant, so the same correction again changes nothing. A lead the night rule
       pulls to now (ADR-0030) is dropped the same way. When the
       new one-shot date is already past, every armed trigger expires and none is created —
       `expired` is §7's status for a trigger that will not fire, so cancelling deletes nothing
       and needs no new status. A trigger that already fired is history and is left alone. A
       `due_at` correction moves no trigger of a unit nobody asked about: nothing a
       unit-keeping capture arms is about `due_at`. **An asked reminder follows its instant**
       ([ADR-0031](adr/0031-reminders-the-user-asks-for.md)): when the unit has `remind_me`, a
       correction of the instant it is reminded about (§7 "An asked reminder": a task's `due_at`
       as much as an event's `event_at`) leaves it the armed reminders a capture of that instant
       arms, decided by `prospection.FollowAsked` with the same carry, move and expiry rules, and
       a day alone read from the correction's own bare date (never from a midnight, so "no, el
       viernes" is Friday at the date-only time, not Thursday at 23:45). A midnight timestamp is
       still a day alone when the unit's latest reminder, at any status (one that already rang
       included, the usual moment for that correction), is `day_only`; any other time of day,
       or a unit whose latest reminder is timed, is a time. The latest reminder is one of the
       armed ones when any is armed, whatever an expired one would have fired after them;
       otherwise the one that fires last at any status. A unit that never had a reminder has
       none to say it was a day, so a midnight timestamp is a time for it, reminded at 23:45
       the evening before; a bare date is the way to a day alone. The flag read is the one of
       the field the reminder is about. **A unit that never had a
       reminder row, at any status, may be armed at once by its first correction**
       (`prospection.FirstAsked`):
       a request refused as past or too late at capture is armed, when the corrected instant is
       ahead, as the capture would have, at once when its lead is behind and refused `too_late` by
       the same margin. One that had a reminder, rung or not, never gets one at once from a
       correction. The due scan reads the instant an asked unit now holds, so a reminder armed for
       the old one is held and re-planned, never sent at its old time. Each move, creation and
       expiry writes its own row — `correction.reminder.moved`,
       `.armed`, `.cancelled` — before its write, change-shaped (`previous`/`next`) so
       `/ui/activity` shows it; if that row fails, the trigger is not touched. A move that changes
       nothing visible (`fire_at` to the second, text, `lead_minutes`, anchor) writes neither row
       nor trigger. `lead_minutes` counts: the due scan reads the event as `fire_at` plus it
       ([ADR-0029](adr/0029-event-reminders-follow-the-users-leads.md) D4), so a correction that
       lands on the same `fire_at` instants but another event still moves the reminder, with its
       row, to refresh the lead.
       **A failed reminder step leaves a partial state**, because the unit and its triggers share
       no transaction: the unit holds the new date, the reminders are unmoved or partly moved,
       the caller gets the error, and the learning signal is not written. The same correction
       again repairs it — the decision is made from what is armed then, and every reminder
       the correction moves or rewrites takes the text the unit says **now** (its title, else
       its body), compared with the unit as it is, so a retry that finds the unit already
       holding the new date, title and body still repairs a reminder left saying the old name.
       Guessing the previous instant from the trigger's own (`fire_at` plus its `lead_minutes`,
       or a legacy recurring one's lead days, exact unless that firing had been pulled forward) is no
       longer how a correction rewrites a reminder's text: it applies only to the preference
       re-arm and the due scan's re-plan, which edit no text.
   - **What it overwrites is recorded before it is overwritten** ([ADR-0016](adr/0016-correction-pre-image.md)).
     The user asked for the change, so the edit is authorised; but *which* unit it lands on is
     inferred, and an inference that destroys is the thing §4 refuses. Writing the previous values
     into the decision's own glass-box row separates the two: the instruction is honoured, and the
     inference stays reversible. The row is written first — if it fails, the edit does not happen.
     - **The pre-image's shape**, settled by the PR that implements it, since ADR-0016 leaves its
       exact keys open: one `correction.applied` row whose `context` carries
       `{unit_id, fields, previous, next, referent}` (plus `degradations` when the reading lost a
       field, §5.1), `previous`/`next` objects keyed by column name (never by position, so a
       reader never consults a tag to know what a value means) —

       ```json
       {
         "unit_id": "u-8f1c…",
         "fields": ["event_at"],
         "previous": { "event_at": "2026-08-14T09:00:00-03:00" },
         "next":     { "event_at": "2026-08-15T09:00:00-03:00" },
         "referent": { "source": "recall", "score": 0.0328, "runner_up_score": 0.0164, "margin": 2.0 }
       }
       ```

       `previous.event_at` is `null` when the column was empty before the edit. `referent.source`
       is `"recall"` or `"explicit"`; the three score keys are **omitted** on the explicit path
       rather than written as zeros — an absent key is the truth, a zero score is a claim nobody
       computed.
   - Recording is not undoing. `/ui/activity` shows the previous value beside the new one,
     read-only; no surface offers it back.
5. **hooks**: dated events arm triggers (§7); `timer` arms an ephemeral timer (§8); a
   `recurring_reminder` (a birthday) arms a recurring trigger — a distinct `type` from `event`,
   not an `event` with a flag; ambiguous references to people leave the unit `incomplete` until
   the disambiguation answer arrives.
   What each kind arms is decided by `internal/core/prospection.Arm`, a pure function of the
   classification and one instant: a `timer` with a `due_at` still ahead arms a timer at exactly
   that instant; a dated `event` arms one trigger per reminder lead still ahead (§7 "Lead
   time"); a
   `recurring_reminder` carrying both a date and a rule arms a recurring trigger anchored on the
   event's own month and day; the same kind with the rule degraded arms the one-shot dated
   occurrence instead, because the capture is honoured and the recurrence is not invented; and
   anything undated, already past, or of another kind arms nothing.
   The effect follows the decision in the same capture: `Arm`'s plan is written as one row, in
   one table, and never both — a `timer` becomes one `timers` row whose `fire_at` is the
   classification's own `due_at`; a dated `event` becomes one `triggers` row per reminder,
   carrying `payload.lead_minutes`, and a `recurring_reminder` one row carrying
   `recurrence_rule` and `recurrence_anchor` — all `kind = time_based`
   with the resolved `interrupt_level` (§7's `NULL` ↔ degraded contract).
   **What arms is not what decides whether a unit is kept — the kind is.** A `timer` persists no
   unit, and §8's "a timer is NEVER a unit" is what routes it before the unit is ever built. A
   dated `event` and a `recurring_reminder` are memory that also carries a nudge: their unit is
   built, persisted and embedded first, and the `triggers` row then hangs off it by `unit_id`.
   That is what §7's "the SAME source unit" and I17 both require in order to mean anything —
   stated here because an earlier reading generalised §8's rule to everything armable, and left
   a vault holding triggers whose `unit_id` was NULL, which no foreign key rejects. A
   `recurring_reminder`'s unit is an `event`: what recurs is the nudge, not what is remembered.
   The capture reports what it armed, because that is the answer the user asked for, and names
   the unit it also stored.
   **What it reports is the instant the armament is ABOUT, never the instant the nudge fires.**
   Those differ for most dated things: a firing sits a lead before the event, and is pulled
   forward to the capture instant when every lead is already behind. A reply names every
   firing of what it armed ("the day before and a few hours before"), the day counted on the
   calendar in the event's own zone. A reply naming the
   firing answers a question nobody asked — "Reminder set for Wed 26 Aug, 15:26" is what a
   correct reading of "el viernes a las 9am" looks like, and it was read as a misparse twice by
   the person who wrote the message. A recurrence reports its NEXT occurrence rather than the
   date the user stated, which for a birthday already past this year is a different year. A
   timer is the one exception and needs no rule: it fires AT its subject, so the two instants
   are the same one.
   Whether the firing was pulled forward is carried as its own fact rather than inferred from
   the two instants. Subtracting them gives a true duration and a false promise — 41 hours reads
   as "the day before" for a reminder that arrives at once.
   Each armed row writes exactly one `decision_log` row: `capture.armed.timer`,
   `capture.armed.trigger` or `capture.armed.recurring_trigger`. Three actions rather than one,
   because their contexts carry different facts — a timer has no lead days, no recurrence and no
   interrupt level — and the row records both the level that was stored and whether the reading
   behind it was degraded.
   - **Status note**: an ambiguous person reference still persists as an ordinary `pool` unit
     with the ambiguity logged, rather than held as `incomplete`. Delivering an armed timer or
     trigger — surfacing it to the user, wording it at fire time — is `m3d`'s.

**Product rule: asking is the EXCEPTION.** Nooma captures with what it has, decides on its
own, leaves an auditable trace, and only asks when ambiguity blocks it (e.g. two different
"Ana"s).

### 5.1 What "degrades to null" means, field by field

Step 1's robustness rule above is a claim about *every* field independently. This section says
what it means in practice, because "degrades to null" has to be true of a truncated stream, a
wrong-typed value and an out-of-vocabulary value alike — three different failures that must not
be allowed to collapse into "the classification failed".

**A classification is never all-or-nothing.** Each field is optional at the type level and
carries its own record of what was lost, so a capture with one broken field still produces a
unit from the fields that survived. The record exists because §11 requires the reasoning behind
an automatic decision to be written down: a decoder that discarded *why* a field vanished would
force the rest of the pipeline to guess.

**The record is on every row the flow writes after the decode.** When a reading lost a field,
the brain stamps each `decision_log` row that capture or correction writes afterwards with a
`degradations` list of `{field, reason}` in its context and names the loss in its rationale. That
is every action from `capture.classify` and `capture.unit.created` through
`capture.classify.unclassifiable` (where the missing `type` is the whole explanation),
`capture.out_of_scope`, `capture.chitchat.answered`, `capture.chat.failed`, the
`capture.armed.*` and `capture.arm.refused` rows, `capture.person_ref.ambiguous`, the
`capture.dedup.*`, `capture.embedding.failed`, check-in (`capture.*checkin.*`) and `relation.*`
rows that handling that capture writes, to `correction.applied`, `correction.ambiguous` and
`correction.reminder.*`. Two things write none: a recall, which writes no row, and
`capture.classify.unparseable`, where nothing was read and so nothing degraded. The scope of
"no `degradations` key means a clean reading" is exactly the rows a capture or a correction
writes. Rows written with no reading at all carry no key and mean nothing by it: the nightly
job's `relation.*` rows, and a relation confirmed or rejected from the UI.

**Truncation is a per-field event, not a per-response one.** A model whose output is cut off
mid-sentence has still emitted complete fields before the cut. Those fields are read and kept;
only what never arrived is missing. The rule is that a member is either read in full or treated
as absent — a half-read value is never stored, because a plausible-looking fragment is worse
than a recorded absence. **A number is complete only when something follows it.** A numeric
member that runs to the last byte of a cut response may have lost digits (a `25` arriving as
`2`), so it is not read, for any field and wherever the object starts (after a code fence or a
line of prose too): a position bound to the wrong reminder is worse than none. A *required*
number cut this way (`weight`, `decay_rate`) is recorded as truncated, not stored as the value
it began with.

The floor: a response from which **no** field can be read at all is not a classification with
every field null. It is a failed classification, and it is reported as one. A payload with no
fields has nothing to degrade.

**A failed classification fails the capture in plain words, and nothing is written** (I31). That
covers a response with no readable field, one with no type, and a classify call that never
answered (key missing, provider unreachable, key rejected, rate limited, timed out). The
failure is raised before the unit is built, so no unit, relation or timer exists for it; the
caller is told which class it was, never a bare internal error, and what it is told carries
neither a credential, a vendor's response body nor the captured text. This is the opposite of a
later step's outage (§5 step 3, the relation judge), which degrades because the unit is already
stored.

**A provider call has a deadline** (I32, `provider_timeout` in §13). A provider that accepts the
request and never answers ends the capture as a timeout at that deadline; it never holds the
capture, or the caller's terminal, open. A caller that hangs up first is logged as `canceled`,
not as a provider that is down.

**A response may carry a preamble around its object, and the preamble is discarded, not
treated as a malformed field.** A model asked to answer with one JSON object and nothing else can
still wrap that object in a markdown code fence, or add a line of its own prose before it — a live
OpenAI model did exactly this, ignoring the prompt's own instruction, and every one of that run's
prompts failed before this was fixed. The decoder locates the object by its first `{` and reads
from there; everything before it is discarded unread and never inspected for meaning. A response
is judged **by the object it carries**, not by whether that object arrived bare. When the first
`{` the decoder finds does not open a decodable object — a stray brace inside ordinary prose, for
instance — that is the same "nothing could be salvaged" failure a response with no object at all
reports: the decoder does not search further for a *later*, better `{`, because guessing which
brace is the real one would trade a loud failure for a silent, possibly wrong, classification.

**A value outside its vocabulary degrades; it is never coerced.** `type` and the six orthogonal
fields above each name a **closed** set of values. A model that answers `type: "grocery"`, or
`list_op: "prepend"`, has said something Nooma has no meaning for, and the honest response is to
drop that one field — not to guess the nearest member, and not to invent a fourteenth type.

This is why the vocabularies are closed in the first place. An open vocabulary would have
nothing to detect against: every answer would be valid by construction, and a model drifting
away from the taxonomy would look exactly like a model using it correctly. Closing the set is
what converts "the model said something odd" from an unnoticed silent event into a recorded one.

The distinction that matters here is between a value of the **wrong shape** and a value of the
right shape that is **not a member** — a `type` recorded as a number versus a `type` recorded as
`"grocery"`. Both degrade the field, and they are recorded as different events, because they say
different things about the model: one is a formatting failure, the other is a vocabulary
failure, and §9's learning loop should not confuse them.

Two vocabularies may share a value without being the same vocabulary — `relation_outcome` and
`state_outcome` both admit `confirmed`, and they diverge on `rejected` versus `denied`. A value
belonging to *some* vocabulary is not the test; belonging to *this field's* vocabulary is.

**Field by field**, then — what a degraded value becomes, and what is lost with it:

| Field | Degrades to | And that means |
|---|---|---|
| `type` | no type | The capture has no taxonomy value, so **no unit is created from it**. Every other field still decodes; what to do about a typeless capture is a decision for the pipeline, not the decoder |
| `normalized_content` | no content | The unit has nothing to store or embed. Recall cannot reach a unit with no content, so this is the second field whose loss is not survivable downstream. **"No content" includes an explicit `null`**, which degrades rather than becoming a claimed empty string — and this is the field where that distinction bites hardest, because `ToUnit` refuses a nil content and a claimed `""` walks straight past that refusal into a stored unit |
| `structured_data` | absent | The one field that cannot fail on shape: it is free-form by definition (§5 step 1), so any value the stream completed is valid. It is opaque to the brain and stays opaque |
| `weight`, λ | no value | Both are required on a stored unit, so the base priors below fill them. A degraded weight is not a zero weight — that distinction is why the fields are optional at the type level rather than defaulting to `0`. **"No value" includes an explicit `null`**, which is a degradation and not a claimed zero: a null arrives as a *present* field, so it never reaches the missing-field branch, and a decoder that reads it into a non-pointer number silently stores the zero instead. The distinction is the field's whole reason for being a pointer, and a pointer field alone does not secure it — the decoder has to read into a pointer too |
| dated fields | no date | The unit is stored undated. Nothing is armed for it (§7), because arming a trigger on a guessed date is worse than not arming one |
| the six orthogonal fields | absent | The resolution that field carried is ignored — the pending check-in, relation or state question stays open. The capture still becomes a unit |
| `interrupt_level` | no value | Absent or out-of-range degrades like any other field (owner ruling 1's Option A); `internal/core/prospection.ResolveInterrupt` (§7) then supplies `default_interrupt_level`, never this decoder — a degraded reading is never coerced into a claimed number here, only at that later layer, and it stays marked degraded there too |
| `recurrence_rule` | no value | A value outside `yearly \| monthly \| daily \| weekly` degrades like any closed vocabulary; `internal/core/prospection.Arm` (§7) still arms the dated occurrence as a one-shot trigger — the capture is honoured, the recurrence itself is not invented |
| `recall_scope` | no scope | One field, degraded whole: terms that are not a list of text, a window whose `on` is outside `told \| when`, an instant that does not read, or a `from` not before its `to` leaves no scope at all rather than half of one, and the recall answers as one that named none (ADR-0048). An empty object, or terms all blank and no window, is no scope and no loss |
| `language` | no language | Absent or outside `en \| es` degrades like any closed vocabulary, and the answer renders in `classify.Fallback()` (ADR-0022). This is the one field whose loss is fully absorbed: no unit is worse off, no decision is deferred, and the only visible consequence is a sentence in English. That is why it is optional on the wire where `weight` is required — a missing weight is a unit that cannot be ranked, a missing language is a reply someone can still read |

**A date is degraded in two distinguishable ways**, and they are recorded separately: a value
that is not text at all, and text that is not a date Nooma reads. Only two date formats are
accepted — a full timestamp carrying its own offset, and a bare calendar date. A bare date has no
offset of its own, so it becomes midnight **in the user's timezone** (on a day whose midnight a DST
change skips, such as Chile's, the first instant of that day), which is supplied with the
request (§5 step 1's injected context) and never read from the machine Nooma happens to run on.
The same vault syncing between two machines in two zones must classify a date identically.

**The prompt shows the timestamp format rather than naming the standard**, and shows it as a
literal rendered from the injected instant itself. "A full RFC3339 timestamp" is a standard's
name; a model that answers `2026-08-04T15:00:00` has obeyed that sentence and is still rejected,
because the offset RFC3339 requires is exactly what the sentence never mentioned. Rendering the
example through the same layout the decoder parses means the shown shape and the accepted shape
are one decision rather than two that happen to agree.

**Absent and truncated are different events**, and the record says which. "The model did not
emit this field" is a fact about the model; "the stream ended before this field arrived" is a
fact about the transport. §9's learning loop draws opposite conclusions from them, and §11's
audit trail would be misleading if it merged them.

That distinction has a limit, stated here rather than papered over: truncation is detectable for
the response as a whole, so a *required* field missing from a cut response is recorded as
truncated. Which **optional** fields a cut response would have carried is unknowable — the model
may never have intended to emit them — and Nooma does not guess. Only the required fields'
absence is reported; an optional field's absence is the ordinary case, not a loss.

**Two base priors fill a degraded weight or λ, and there are exactly two.** §2 says type orients
the direction and the self-model personalizes the value — both of which the *model* does, through
the prompt. So a degraded weight does not fall back to a per-type table of hand-tuned numbers:
inventing nine of those would be inventing calibration this document never stated, in the one
place it says the model decides.

The two numbers are the ones the schema already declares as its column defaults, and they are
pinned to it by a test that reads the migration off disk. One number, in two places that cannot
drift apart — not two numbers that agree today. §13 carries them in the calibration table.

Neither may be zero, and that is the failure worth naming: a unit born at weight 0 is
indistinguishable from one the user ignored for months, and a λ of 0 never decays at all, so §6's
archiving pass can never reach it. Both look like ordinary data and neither violates a NOT NULL
constraint.

**The user's timezone reaches the model inside the instant, never from the environment.** §5
step 1 injects the local date, its weekday, the local time, the UTC offset and the calendar from
today so the model can resolve "tomorrow" and "on Friday", and the brain is forbidden from reading
any of them from the machine it runs on. All travel inside the single timestamp the pipeline reads
once per capture: its calendar date is the local date, its offset is the user's offset, and the
calendar steps that date forward in the same zone.

**It is the offset that is injected, not the zone's name**, and the distinction is not
cosmetic. Go's `time.Local` is a sentinel `Location` whose `String()` is the literal `"Local"` on
every machine, whatever zone that machine is in — so a prompt rendering the zone's *name* told
every model `User timezone: Local` and then asked it for absolute instants, which is a label no
offset can be derived from. The offset is the half of the zone an instant genuinely carries, and
the half the model has to write. A named zone is only ever available in a test fixture built with
one, which is why no test that asserted the name could observe the defect.

This is why there is no timezone setting anywhere in Nooma's configuration. Adding one would
create a second source of truth for a fact the timestamp already carries, and the two would
disagree the first time either changed. The known limit: a vault hosted for a user in a zone
other than the process's would need this revisited — which is multi-tenancy, deliberately out of
scope for v1.

The web UI reads the same zone and no other: every time field it displays, every activity change
value that is, as a whole, one RFC3339 instant, and every RFC3339 instant inside the brain's own
sentences (a decision's rationale, a refusal, a chat reply) is converted from UTC to the zone of
the injected clock's instant, once per request, and the page says which zone it used. In those
sentences a token glued to a letter or digit, or inside a URL or query, is not converted. Each
instant keeps the offset in force at that instant, not the clock's. Everything else is shown as
written, in particular the user's own captured text (a unit's content, a digest line, a change
value that is text) even when it contains an instant. Presentation only — stored values and API
responses stay UTC.

**The vocabularies the model is offered are the same ones the decoder accepts.** The prompt does
not restate the taxonomy in prose; it renders each closed set from the same declaration the
decoder matches against. A value added to a vocabulary therefore reaches the model with no second
edit, and the model can never be asked for a value that would then be rejected as
out-of-vocabulary — a failure that would look like the model misbehaving when it was the prompt
that was stale.

**Two degradations stop a capture from becoming a unit at all**, and they are the two §5.1's table
already marks as unsurvivable. A capture with no `type` has nothing to decide from; a capture with
no `normalized_content` has nothing to store or embed, and storing it empty would create a unit
that exists and can never be found — the full-text index holds nothing for it and its embedding is
of the empty string. Both are reported as failures rather than written as rows, because a capture
that failed loudly can be retried and an unreachable row cannot even be noticed.

Every other degradation still produces a unit. That asymmetry is the point: the classification
degrades field by field, and only the two fields the unit cannot exist without are allowed to stop
it.

**Provenance is the caller's fact, never the brain's.** Which channel a capture arrived through —
chat, the UI, anything added later — is known only at the edge that received it, and it travels
inward as data. Nothing in the decision layer names a channel, so nothing has to be revisited when
a new one is added; a default baked in at the centre would not fail when it was wrong, it would
record the wrong provenance and look correct.

### 5.2 The scored fusion — a named output of the same mechanism

Step 2's hybrid recall and step 4's correction referent gate share one fusion mechanism, not
two: Reciprocal Rank Fusion, `score(d) = Σ w_i/(k + rank_i(d))` (§5 step 2,
[ADR-0010](adr/0010-hybrid-recall-fusion.md)). Step 2 has only ever needed the resulting order;
step 4's gate needs the scores themselves, to compute the ratio between the top two candidates
that decides whether the referent is unambiguous (§5 step 4). So the mechanism gains a second,
additive output alongside its existing ranked-ids form: the same computation, keeping each
candidate's score. The ranked-ids form is a projection of the scored one, not a second
implementation — one place for ADR-0010's own bias to live.

**Every fused score is strictly positive**, and that is load-bearing, not incidental: a
candidate is returned only when it is present in at least one of the fused lists, and every term
`w_i/(k + rank_i(d))` is positive whenever the list's weight `w_i` is positive (§13's
`weight_vector` and `weight_lexical` both default to 1.0), `k = 60` is positive, and
`rank_i(d)` is at least 1 — so a sum of one or more positive terms is positive. §5 step 4's gate
divides the top candidate's score by the runner-up's; strict positivity is what makes that
division always defined, for any candidate set the gate ever sees.

## 6. Nightly consolidation ("sleep")

One pass per night at 03:00 local — a constant, not a setting ([ADR-0025](adr/0025-the-schedule-is-not-a-setting.md)) —
phases IN ORDER, each one a pure function over the vault, individually invocable:

```
expire_incomplete → archive → strengthen → connect → derive → reweight → pattern_eval → title → learn
```

`config.consolidation_enabled = 0` suppresses the nightly pass **and** [ADR-0009](adr/0009-scheduler-downtime.md)'s
boot catch-up — the two are one body of work behind two triggers.

1. **expire_incomplete**: `incomplete` units older than 24 h are resolved, and promotion is the
   default: **promoted with what they have**, unless the ambiguity was put to the user and left
   unresolved, in which case the unit is **archived** instead — the `incomplete → archived`
   transition §1 already names. This is §1's own two-outcome text, restated here rather than
   left to contradict it: an earlier revision of this section described only promotion, and §1
   described both outcomes and named the transition the status vocabulary reserves for the
   second one. Promotion is the default and archival is the exception a caller must evidence,
   never the reverse — nothing in M2 can record that an ambiguity was put to the user and
   settled (a producer for that evidence arrives later), so defaulting to archival here would
   silently cool every ambiguous capture, the opposite of "cautious to capture"
   (`internal/core/consolidation.ExpireIncomplete`).
2. **archive**: `effective_weight < weight_threshold` (default 0.5) → `archived` — the
   comparison is **strictly** less than; a unit sitting at exactly `weight_threshold` is not
   archived. **That protection lasts zero seconds and no longer**, which is worth knowing
   before relying on it: `effective_weight` decays continuously with elapsed time (§2), so a
   unit stored at exactly the threshold is strictly below it by the next instant. The strict
   comparison is a boundary rule, never a safe harbour — §2's own scale paragraph and
   [ADR-0023](adr/0023-the-prompt-states-the-scale.md) exist because a real capture landed on
   that boundary and was archived sixty-two seconds later. At the shipped defaults, this composes with §2's revive and resurface guarantees:
   one direct revive always clears the archive band (`revive_gain * weight_ceiling >
   weight_threshold`), and spreading activation alone, at maximum hop distance, never does
   (`resurface_attenuation ^ resurface_max_hops * weight_ceiling <= weight_threshold`) — both
   are properties of the chosen defaults, not a general guarantee, since `weight_threshold` is
   configurable per vault through the `config` row
   (`internal/core/consolidation.Archive`/`ResolveWeightThreshold`). `weight_ceiling` is not:
   §13 marks it neither ⚙ nor configurable, and no `Resolve*` reads it — it is a bare constant.
3. **strengthen**: re-evaluates relation strength with accumulated evidence — both endpoints'
   `last_touched_at` at or after the previous pass (`since`) counts as co-use, and a qualifying
   relation's strength rises asymptotically toward 1: `s' = s + strengthen_gain * (1 - s)`.
   `since == nil` (the vault has never consolidated) evaluates nothing — accumulated evidence over
   no interval is no evidence. Strength never falls here: this document gives exactly one way it
   moves down — the user rejects the relation, which deletes it (§4) — and decay is never consulted
   by this phase (`internal/core/consolidation.Strengthen`).
4. **connect**: ranks up to `connect_source_limit` (20) live, recently-touched units by
   effective weight, and for each runs hybrid recall (§5.2's fused ranking) to find up to
   `connect_candidate_k` (5) unjudged candidates. The per-night provider cost is **one
   product**, `connect_source_limit * connect_candidate_k` = at most 100 judge calls, and that
   product — not the two factors separately — is the number actually calibrated
   (`internal/core/consolidation.SelectConnectSources`/`ConnectPairs`). A candidate already
   related to its source is excluded regardless of which direction the existing relation runs
   or its type — the exclusion key is the **unordered** pair, a stated and reversible choice
   that spends a possible second relation type between the same two units to save a judge call
   against this per-night budget (`CanonicalPair`, used for this lookup only — a stored or
   proposed relation still runs `source → candidate`, per §4's own direction rule). A
   judgment is read by `relation.Propose`, the rule capture applies (§4), so a duplicate found
   at night is stored typed `duplicate` too. New relations get `created_by='consolidation'`
   (`internal/core/consolidation.ProposeRelation`).
5. **derive**: derives/updates self-beliefs from units (§10), rendering each one's key as
   `derived/{facet}/{key}` (`internal/core/consolidation.DeriveTopicKey`). The units a pass
   derives from are the same recently-touched, effective-weight-ranked, `connect_source_limit`-
   capped selection `connect` uses (item 4 above) — the identical function, but `derive` re-runs
   it over its own fresh read rather than reusing `connect`'s, so `--phase=derive` alone behaves
   the same as slot 5 of a whole pass (`internal/brain`'s own single-execution-path rule: caching
   one phase's read for another would make the two paths differ). Dedup runs **two defenses**:
   (1) existing beliefs placed in the derivation prompt itself, so the judge sees what already
   exists before proposing something new — the prompt builder
   (`internal/core/consolidation.BuildDerivePrompt`, rendering every active belief's
   `topic_key`/`content`, or stating plainly that none exist yet when there are none) and the
   `internal/brain` orchestration that calls it are both **shipped**; (2) a semantic merge over
   embeddings, cosine ≥ 0.85, for whatever the first defense's prompt-side judgment would still
   let through (`internal/core/consolidation.MergeProposals`) — **shipped**: a proposed belief
   merges into the nearest existing one at or above that threshold, or becomes a new belief
   otherwise. A belief that merges is **reinforced**, not duplicated: its confidence rises toward
   1 by the same asymptotic law `strengthen` uses for relation strength, at
   `belief_reinforce_gain` (default 0.10) — `internal/core/consolidation.Reinforce`.
   A **third rule, the retired shield**, runs ahead of the two defenses: what the user retired
   does not come back. A proposal is skipped when (1) its key is a retired belief's key, or (2)
   a retired belief is its nearest retired neighbour at the same 0.85 and no active belief is
   strictly nearer — a **tie goes to the retired belief**, because the user's word wins. The
   skip is a `consolidate.derive.belief_skipped` row naming the reason (`retired_topic_key`,
   `retired_similar`, `changed_since_read` when the store refused a write the user changed
   under derive, or `unusable_vector_retired_unchecked` for the fail-closed case below) with the similarity only when a semantic match decided it — a refusal never
   aborts the pass. Precedence, first match wins: retired key, retired nearest, the key of a
   belief the user wrote or edited (reinforce it), active nearest (reinforce it), create
   (`internal/core/consolidation.RouteProposals`). **Derive may reinforce a user-stated belief,
   never rewrite its text**: the key of a belief that is not `derived` raises its confidence and
   writes nothing else, even when another active belief is semantically nearer; the upsert of an
   active `derived` key still overwrites in place, the only overwrite the store permits (§10).
   **The embedding cost, stated rather than left implicit (owner ruling Q2, option A)**: `derive`
   embeds in memory and discards the vectors after — no schema change, no `belief_embeddings`
   table, no stale-vector problem when a belief's text is later edited — but only **when a
   proposal still needs a semantic comparison**: a night with no proposal, or whose every
   proposal is already decided by a retired key, makes no embedding call at all. Otherwise it
   embeds every active belief, every **retired** belief (which grows only by explicit user
   action) and each proposal still to be compared. The cost is one provider call per belief
   per such night, growing with the belief count; this is accepted because the self-model is a
   handful of facets by construction (§10's five-facet vocabulary), not an open-ended corpus. If
   belief counts ever reach the hundreds, a persisted `belief_embeddings` table (option B)
   becomes the right trade — that migration is `m2c`'s to make if it ever becomes true, not this
   change's. **A vector that cannot be compared does not fail the pass.** A retired belief whose
   embedding fails, or is non-finite, zero or of the wrong dimension, is dropped from the
   comparison for that night and logged as `consolidate.derive.retired_embed_failed` with its
   cause (it is still matched by key, so it is never re-derivable under its own key; a
   paraphrase under another key is caught only semantically). A proposal whose vector is
   unusable — non-finite, zero or of the wrong dimension — **fails closed when any retired
   belief exists**: it cannot be checked against what the user retired, so it is skipped for
   the night with a `consolidate.derive.belief_skipped` row (reason
   `unusable_vector_retired_unchecked`, with its cause), and neither created nor reinforced.
   With no retired belief there is nothing to miss: it is created, or reinforces a user-stated
   key, without a semantic comparison, and its rationale says so. The reference dimension is
   the first active belief's vector, else the first usable proposal's. An active belief or a
   proposal whose embedding call fails, and a cancelled context, still abort the phase. An
   active belief whose vector is zero or non-finite is not an embed
   error and is not screened: it fails the merge, and the phase aborts, whenever at least one
   proposal is comparable; a night where no proposal is comparable never builds the merge and
   does not notice it.
6. **reweight**: post-connection weight adjustments (decay materialization remains optional and is
   not exercised by M2's `reweight`) — every unit a new relation joined this pass spreads
   activation to its new neighbours through §2's resurface mechanism, over this pass's new edges
   only, merged per unit by the highest boosted weight across origins. Materialization is declined
   here, not forbidden: §2 already defines `last_touched_at` as the vault's record of *direct* use,
   and a bulk write moving it for every sufficiently old unit would make that reading false for
   exactly the untouched units where it matters — `strengthen`'s own co-use predicate, three phases
   earlier in the same pass, would then see the consolidation pass itself as a user
   (`internal/core/consolidation.Reweight`).
7. **pattern_eval**: runs the pattern watchers (§7): goal stagnation, mental load accumulation.
8. **title**: names the live units that carry an `event_at` or a `due_at` and still have no
   title ([ADR-0065](adr/0065-a-dated-unit-is-named.md); capture and correction name the ones
   they can, §5; this catches the legacy units and whatever the model could not name then).
   At most `title_backfill_per_pass` (50) a night, chosen by
   `internal/core/consolidation.SelectToName`: units with a reminder still armed first, the
   soonest to fire first; then instants ahead, nearest first; then past instants, most recent
   first; ties by id. Each is named by the capture step (the `unit_title` task through the
   provider bound to `capture_processing`, `ResolveTitle`, written only where the title is
   still `NULL`, so a title written meanwhile is never overwritten and a lost race logs
   nothing) and its armed reminders then say the title, each rewrite recorded first as a
   `consolidate.title.reminder_retexted` row (field `action_text` only). A title written is a
   `consolidate.title.named` row with `previous` null and the `next` title; a unit the model
   was asked about and gave nothing usable for (provider error included) is a
   `consolidate.title.unnamed` row with its reason, keeps its slot, and is tried again the next
   night, one call a night that is accepted over an attempt counter. A failure on one unit
   never ends the pass: a provider error, an unusable answer and a failed title write (a store
   error in `NameIfUntitled`) are each logged `consolidate.title.unnamed` and the pass
   continues. A failed read of the candidates or of a unit's reminders, a failed
   `decision_log` row and a failed rewrite of a reminder's text end it, as in every phase
   (the title, if already written, stays). With no provider
   bound the phase writes nothing. Content, instants and status are never touched. It sits
   before `learn`, which reads what the others wrote; it is a ninth phase beside the eight
   [ADR-0005](adr/0005-v1-scope.md)'s v1 scope names, a scope statement and not a supersession.
9. **learn**: the learning module consumes new signals (§9). ALWAYS last. Through M4 this slot
   performed no work. Since M5 it runs the relation rule for every type with typed verdicts
   (§9), writes each change stamped with the pass's own instant, and records it as one
   `consolidate.learn.relation_threshold` row. A night that changes nothing writes nothing.

Every decision with an effect (archive, connect, derive, adjust) writes to the
`decision_log` (§11).

## 7. Prospection — the proactive lobe

**Triggers** have their own lifecycle (a separate table, not a field on units — one event can
have N nudges; a pattern watcher does not hang off any unit):

- `kind`: `time_based` (fire_at; armed by capture or by the user) | `event_based` (condition
  evaluated in the capture hook) | `pattern_based` (condition evaluated during consolidation).
- `status`: `armed → fired → …` | `dismissed` | `expired`.
- **Staleness** ([ADR-0009](adr/0009-scheduler-downtime.md)): overdue is measured from the first
  instant the item could actually have been delivered, not from `fire_at` directly —
  `DeliverableFrom(fire_at)` for a trigger (that day's quiet-hours end, if `fire_at` falls
  inside them), `fire_at` itself for a timer, which is exempt from quiet hours (see below).
  This exists because the quiet-hours window (seven hours, `[00:00, 07:00)`) is longer than
  `trigger_staleness_hours` (six): measured naively from `fire_at`, every trigger armed
  between 00:00 and 01:00 would expire before the user woke, every night. Past that first
  deliverable instant, `trigger_staleness_hours` (6,
  `internal/core/prospection.TriggerStalenessHours`) and `timer_staleness_hours` (3,
  `internal/core/prospection.TimerStalenessHours`) govern expiry, quiet hours are evaluated
  before staleness, and overdue by more, a trigger goes `expired` (a one-shot one only on a pass that can speak, ADR-0032) and a timer goes
  `cancelled` — never fired (ADR-0009). A delivered-but-late item mentions the delay
  explicitly once overdue reaches `delay_caveat_minutes` (15 minutes — three shipped
  `proactive_check` ticks, `internal/core/prospection.DelayCaveatMinutes`).
- Delivery lifecycle: `fired_at` (fired) → `surfaced_at` (delivered to the user) →
  `responded_at` + `resolution` (`engaged` | `declined` | `self_healed` — fresh activity
  resolved it before the user answered). One whose event passed first lapses (ADR-0032). One
  that reached the user and that nobody answered closes by itself (`ExpireUnanswered`: `fired`
  to `expired`, `surfaced_at` kept, `responded_at` NULL); it went out, so it still covers its
  lead (`FiredForUnit`), and no answer reaches it. Asking it again restamps `surfaced_at`
  (`Reask`), so `surfaced_at` is the last time it reached the user.
- **The due scan** reads the clock once and judges every trigger and timer that has come due
  against that one instant, so a pass's verdicts are consistent with each other. It decides
  nothing itself: staleness, quiet hours and the deliverable-from shift above are all evaluated
  by `internal/core/prospection`, and the scan owns only what a verdict means for a column —
  `stale` expires a trigger and cancels a timer, and a timer's `deliver` fires it. The
  vocabulary is iterable as `prospection.AllVerdicts()`, which is what lets that mapping be
  swept member by member rather than written as a switch a fifth verdict would slip past.
  **A trigger's `deliver` writes nothing at all, and stays `armed`.** Nothing can surface a
  fired trigger yet, so moving it to `fired` would record a delivery that never happened and
  drop it from the next scan's read; it waits, and the scan that can deliver it will find it.
  A deferred trigger writes nothing either: quiet-hours deferral is recomputed every pass from
  `fire_at` and the current instant and needs no persisted state, so it resurfaces by
  arithmetic rather than by a row. Quiet hours being evaluated before staleness has a
  consequence worth stating: a trigger that is already overdue *during* the window is deferred,
  not expired — it is never declared stale inside a window in which it was refused delivery,
  and it expires on the first pass after the window ends.
- **Recurrence**: `recurrence_rule` (`yearly` | `monthly` | `daily` | `weekly`) +
  `recurrence_anchor` (`{month, day, weekday}`). **Which fields of the anchor a rule reads is
  the rule's own business**: `monthly` ignores the month, `weekly` reads only the weekday, and
  `daily` reads no anchor at all, because "every day" names no day.
  **The weekday is optional and its absence is meaningful.** Sunday is the zero value of a
  weekday in most calendars and in Go's own type, so a stated Sunday and an unstated weekday
  are only distinguishable if absence has its own representation. A weekly rule whose weekday
  never arrived falls back to the yearly reading of the date the user did state, rather than
  repeating on a Sunday nobody asked for. A daily occurrence is simply the next `recurrence_anchor_hour` strictly after the
  instant being re-derived from, built on the wall clock so a day on which the zone shifts is
  still one calendar day. On firing, or expiring, the next one is armed in the same write
  (`TriggerRepo.Rearm`, [ADR-0034](adr/0034-a-recurring-reminder-rings-on-its-day.md)) pointing
  at the SAME source unit — memory is not duplicated, only the nudge is re-armed; the fired row
  stays fired. It is the first occurrence after the row's `fire_at` that is not over
  (`prospection.Rearmed`), so a server down across several rings **at most once** on return.
  **The vocabulary is declared twice and must stay one set.** Classification decodes it and
  prospection acts on it, and prospection imports classification rather than the reverse, so
  the conversion between them lives at prospection's own call site. That conversion is written
  with one case per member and is swept against both `AllX()` declarations in both directions
  — a member added to either side alone fails the sweep. Written as a fallthrough it would be
  total only for as long as the set does not grow: an unhandled member becomes `yearly`
  silently, which arms a weekly reminder once a year with nothing recorded anywhere to say so.
  The next occurrence is **always re-derived from the anchor**, never advanced from the previous
  one, and a day the target month does not have **clamps to that month's last** rather than
  overflowing into the next. The two rules hold each other up: 29 February advanced by a year is
  28 February, and advancing *that* is 28 February forever, so the anniversary drifts off its own
  date after one leap cycle — and a day-31 monthly reminder does the same after its first
  February. Re-deriving makes occurrence *N* the same instant however many times the trigger has
  re-armed, which is what lets re-arming be a pure function of `(rule, anchor, now)` rather than
  of the trigger's own history. Skipping the months that lack the day is rejected for the obvious
  reason: a day-31 reminder would fire seven times a year and never in February.
  Occurrences land at the anchor's time of day (`recurrence_anchor.at`): the event's own time,
  or `date_only_reminder_at` for a bare date (a local midnight, as an unasked one-shot reads it).
  A row armed before ADR-0034 has none and lands at `recurrence_anchor_hour` local, which is
  deliberately not midnight. How many
  days a month has is read from the calendar, never from the user's zone: a zone that deleted the
  very day being looked up would otherwise report the wrong length — Pacific/Kiritimati skipped
  1994-12-31, so asking it for December's last day answers "the 1st", and every anchor above the
  first would clamp there. An anchor whose month or day is out of range is clamped into range
  rather than normalised, because normalising moves the occurrence into a month, or a year, the
  user never named.
- **Lead time** ([ADR-0029](adr/0029-event-reminders-follow-the-users-leads.md)): a dated
  `event` is reminded once per lead. A **timed** event, at each of the user's leads before its
  instant — by default 24 hours and 2 hours, as absolute durations. A **date-only** event — an
  `event_at` at exactly local midnight in the user's zone (the clock's), which is how a bare
  date is stored (§5.1) — once, the day before at the user's reminder time, by default 09:00
  local. Each lead is stored in its trigger's `payload.lead_minutes`.
  **No lead nobody asked for rings on the day the event was told**
  ([ADR-0037](adr/0037-no-default-ring-on-the-day-an-event-is-told.md)): one whose nominal
  instant is ahead and on the local day the user told Nooma about an event on a later day is not
  armed, so "tomorrow at 10", said at 08:44, is reminded at 08:00 tomorrow only, and the reply
  names only that. When that would leave no lead ahead and none asked, the nearest stays (a
  date-only event tomorrow told before 09:00 keeps its 09:00 reminder today). An asked lead is
  untouched. A ring kept on the told day is named in the reply as today at its hour ("Te aviso
  hoy a las 9:00."), read from the capture instant, never as "the day before". The told day is a capture's own, and a correction's own (`prospection.Follow`); a
  preference re-arm and the check pass's re-plan take the unit's `created_at`, so the dropped
  lead does not come back on the capture day and a day-before reminder armed earlier stays.
  **Nothing rings at the moment it is told**
  ([ADR-0039](adr/0039-a-kept-ring-is-never-at-once.md)): on the told day, a reminder nobody
  asked for of an event on a later day is never sent at once — not the at-once reminder of every
  lead behind, and not a lead the night pulled to now ("05:00 tomorrow", said at 22:30). When
  that leaves none, the one reminder rings on the event's own day at the user's reminder time
  (09:00), or at quiet end when that is not before the event (a date-only event being its whole
  day), quiet hours applying as to any reminder, and serves no lead; a correction arms it as a
  capture does. With neither before the event, none is set and `capture.arm.refused`
  (`quiet_hours`) says why. "Mañana renuevo el pasaporte", said at
  13:32, is reminded tomorrow at 09:00 ("Listo, anotado para mañana. Te aviso ese día a las 9:00."). **An event on the told
  day itself** ([ADR-0047](adr/0047-nothing-unasked-rings-at-once-on-the-told-day.md)) is held to
  the same principle: a lead still ahead is kept, one behind or pulled to now is dropped, and
  with none left there is no reminder. The unit is stored, `capture.arm.refused`
  (`leads_behind`) says why, and the reply names what was read and promises no ring ("Listo, anotado
  para hoy a las 21:00."): "hoy a las 21", told at
  17:14 with a 4-hour lead, rings nothing; with the default leads it rings at 19:00 alone. A live
  reminder already due keeps its instant, and a correction expires the rest with that reason. An
  asked event's leads nobody asked for follow it too. A re-plan on a later day keeps ADR-0032's
  catch-up, and a lapse on the capture day still owes it. A preference re-arm on a later day can
  still pull an armed reminder to now, a known limit of ADR-0047.
  **The leads and the reminder time are the user's preferences**, not calibration: two
  `config` columns, `event_reminder_leads` (a JSON array of minutes) and
  `date_only_reminder_at` (`HH:MM`), read at arm time by capture and by a correction alike,
  each resolved by `internal/core/prospection.ResolveReminderPrefs`. `NULL` means never chosen,
  so a later change of default reaches everyone who never chose; a stored value that fails
  validation falls back to its own default. Valid: 1 to `max_event_reminder_leads` leads, each
  a whole number of minutes from 1 to `max_event_lead_days` days, no two equal; a time from
  `00:00` to `23:59`. **An event can carry its own leads** (`units.reminder_leads`, the same
  JSON array, [ADR-0038](adr/0038-an-event-can-carry-its-own-reminder-leads.md)), written by
  a correction (§5 step 4) or by the capture whose chat message named them (I44,
  [ADR-0045](adr/0045-a-message-names-its-own-leads.md): "dentista mañana a las 10, avisame 1
  hora antes" is `[60]`; an `event` with a time of day and leads valid as a preference, else the
  capture ignores them; a `remind_request` beside them is ignored, so the unit is not asked, and
  the answer names the rings as said, "Te aviso 1 hora antes.", and a ring serving none of them
  by when it rings, "Te aviso ese día a las 9:00."; read with a chat or none, and a task keeps its
  reminders as before): every plan of that event — the
  capture, the correction, a later date correction, a preference change and the due scan — uses
  them in place of the user's (`ReminderPrefs.WithEventLeads`), and the told-day rule leaves
  them, since the user named them, but none is sent at once on the told day: a behind one, or
  one the night pulled to now, is dropped as ADR-0039 drops it (ADR-0045); `NULL` follows the
  preferences. A change of preference
  re-arms every armed one-shot reminder of an event still ahead, through the decision a
  correction uses (`prospection.Follow`), and of an asked unit of any
  type with its instant ahead (`prospection.FollowAsked`: the asked
  reminder is carried beside the leads, not taken for a surplus one, at the remind-me lead in
  force, and a day alone is read from its armed rows' `day_only`, so the date-only time moves it
  and the lead does not), each move, creation
  or expiry recorded before its trigger write as `config.reminder.moved|armed|cancelled`; an
  event already past and a recurring reminder keep theirs. A reminder this creates takes the
  interrupt level of the event's earliest armed reminder. A re-arm that reaches every event
  records `config.reminders.followed`. **A reminder already sent is never sent again because of
  a preference save**. Each one-shot reminder records the event instant it is about and every
  user lead it serves (`payload.event_at`, `payload.user_leads_minutes`): several when leads land
  on one instant and go out as one reminder. A lead is covered when a reminder of the unit that
  already went out was about the same event instant and served that same lead, or went out,
  about that instant, at or after the lead's quiet-moved time. A send about another instant, such
  as the date before a correction, covers nothing. A row armed before these were recorded is
  placed by `fire_at + lead_minutes` and covers by time only; one with no lead (pulled to now, or
  armed at once) that went out before the event's current instant is taken as about that
  instant and covers by time only. For those old rows alone, a send about the date before a
  correction may therefore cover the new date. And any reminder armed before these keys, with a
  lead or without, that already went out may be sent **at most once more per lead it covered**,
  after preference changes that move that lead's slot past the send: the reminder that re-arms a
  lead records it, so no later save sends that lead again. One old reminder that served several
  leads can thus be followed by one more send for each of them. Both are accepted residual risks for reminders armed
  before these keys only. A reminder carried by a re-arm or a correction is
  rewritten whenever the instant it is about or the leads it serves change, a lead merged into
  it at an unchanged time included, and an old row gains both keys the first time it is carried. The
  re-arm plans only uncovered leads (`prospection.FollowSent`), and a live reminder of a lead no
  longer planned expires as covered. An event with nothing armed is not re-armed, so a lead
  added after all of its reminders went out is not armed (the change re-arms *armed* reminders). **A save that changes nothing creates, moves or re-sends no
  reminder**, except to finish a re-arm that stopped part way, which a `config.updated` row
  written after the last `config.reminders.followed` row marks as pending (both compared by
  insertion order). When that `config.updated` row could not be written either, nothing marks
  the re-arm pending and the reminders it did not reach move with the next change. When the
  re-arm completes but its `config.reminders.followed` row cannot be written, the change still
  reads as pending and the next save runs the re-arm again. An event at genuine
  midnight is read as date-only: the classification does not say whether a time was stated.
  **A lead already behind is skipped**, never offset into the past: arming there would hand
  §7's own staleness gate a trigger born expired. When every lead is behind and the event is
  not, a capture arms **no reminder at once** (ADR-0047): an event on a later day is reminded on
  its own day (ADR-0039), and one today gets none. A correction follows §5 step 4 and never
  creates an at-once reminder either; the one unasked at-once reminder is the catch-up below.
  **The night is respected at arm time** ([ADR-0030](adr/0030-event-reminders-are-pushed-and-respect-the-night.md)):
  every instant above, the at-once one included, is adjusted before it is stored, by
  `internal/core/prospection.eventReminders`, so the reply, the trail and a correction (§5
  step 4, which plans through the same function) all name the instant the reminder really
  fires at. One whose instant falls in quiet hours `[00:00, quiet end)` local is armed **at
  that night's quiet end** when that is still before the event, and otherwise **the evening
  before at the evening time**: earlier, never later. Both are the user's preferences, like the
  leads: `config.quiet_hours_end` (default 07:00, `quiet_hours_end_hour`; valid `00:01` to
  `max_quiet_end_hour`:00) and `config.evening_reminder_at` (default 22:00,
  `default_evening_reminder_hour`; valid from the resolved quiet end to `23:59`, so the evening
  is never itself quiet), resolved by the same `ResolveReminderPrefs` and read at arm time by
  capture and correction; the due scan reads the same quiet end (below). One whose adjusted instant is behind the arming instant is armed at once when that
  instant is outside quiet hours (except on the day the event is told, when it is dropped:
  ADR-0039, ADR-0047); when it is not, no allowed instant is left before the
  event and the reminder is not armed — a capture records why, `capture.arm.refused` with
  reason `quiet_hours`, the unit stays stored, and an unasked event's reply names what was read
  with no ring ("Listo, anotado para mañana a las 0:30.", ADR-0047). Two reminders the adjustment lands on one
  instant are armed once. `payload.lead_minutes` is the adjusted instant's distance to the
  event, so `fire_at + lead_minutes` still names it; a reminder armed at once — the at-once one,
  or a lead pulled to now — carries no lead. A 05:00 flight is reminded at 07:00 and at 22:00
  the day before; an 08:00 flight's 2-hour reminder goes out at 07:00. A correction that leaves
  a reminder no allowed instant expires it with the reason `quiet_hours`, not as a past date.
  **An asked reminder** ([ADR-0031](adr/0031-reminders-the-user-asks-for.md)): a unit of any
  kind that persists one and whose classification reads `remind_request: true` (an absent or
  degraded value does not ask, [ADR-0033](adr/0033-the-model-understands-the-code-acts.md)) is
  stored with `units.remind_me` set and armed through `prospection.Arm`'s `asked` argument, at its instant (an event's `event_at`, otherwise
  `due_at`, then the other field). A **named time** is reminded `remind_me_lead` before it,
  default `default_remind_me_lead_minutes` (15). The planner reads it from the resolved
  preferences (`prospection.ReminderPrefs.RemindMeLead`, 1 minute to `max_event_lead_days` days
  when set), stored in `config.remind_me_lead_minutes`. A **day alone** is reminded that day at the
  date-only time. An `event` keeps its ADR-0029 leads and gains the asked one; those leads read a
  date alone from the model's bare date, not from a midnight, for an asked unit. A lead already
  behind while the instant is ahead becomes a reminder **at once**, even when other leads are
  still ahead, and is refused `too_late` only when less than `at_once_margin_minutes` remain
  before the instant or, for a day alone, before the end of its local day: exactly that many
  minutes left still arms. An asked `recurring_reminder` with a rule ("todos los días a las 9pm") keeps
  the recurring trigger below, on its occurrence and with no lead, its time read from `event_at`
  or else `due_at`: a one-shot would drop the repetition asked for. An asked task or event that
  carries a rule is, until a later link, its one-shot occurrence. **A named time is not moved or dropped by quiet
  hours, and neither is any asked reminder armed at once**: "a las 6:30" said at 06:20 rings at
  once, and the delivery gate does not defer such a row (`payload.night_exempt`) and measures its
  lateness from its own `fire_at`. A day alone keeps the night rules. The gate judges an asked
  row day-granular only by its `day_only` key, so an asked named midnight passes at midnight; a
  row nobody asked about keeps the midnight reading. A timer, and a unit nobody asked about, arm
  as before. Capture writes the payload keys `asked`, `day_only` and `night_exempt` the gate
  reads. The reply is built by code (ADR-0064, §5 step 2). It names the instant and the reminder: "Listo,
  anotado para el sábado 17 de octubre a las 10:00. Te aviso 15 minutos antes." (a lead under an
  hour is said in minutes), and for a day alone the day and the hour it rings ("Listo, anotado
  para el sábado 17 de octubre. Te aviso ese día a las 9:00."), every ring named, so an asked
  event on a day alone says the day before too ("Te aviso el día anterior y ese día a las
  9:00."); a recurring reminder, when it rings every time, at its anchor's weekday, day or date
  and time ("Listo, te aviso todos los días a las 21:00.", "todos los lunes a las 8:30", "el día 31
  de cada mes a las 18:00", "todos los años el 23 de octubre a las 9:00"; `phrase.Every`). The
  day is a name when it is yesterday to the day after tomorrow ("mañana a las 10:00") and the
  full date otherwise, counted on the calendar in the user's zone; a clock is 24-hour with no
  leading zero, "a la 1:00" for one o'clock, and every clock a reply says (a lead's included)
  is written by `phrase.Clock`, so one message never mixes `09:00` and `9:00`. An
  asked unit that arms nothing (`no_date`, `already_past`, `too_late`) is still stored with
  `remind_me` set, writes one `capture.arm.refused` row carrying `asked`, and its reply says why
  ("Lo anoté, pero no te puse aviso: esa hora ya pasó.").
  A **recurring reminder** keeps one trigger **on** its next occurrence (ADR-0034); one armed a
  week ahead before it keeps that instant and re-arms on the occurrence. Triggers armed before
  ADR-0029 keep the instant they were armed for; a correction of their date re-arms them as the new set.
  A recurring reminder's `event_at` is an **anchor**, not a spent instant: its year is discarded
  and only the month and day survive, so a birth date decades past still arms. The at-or-before-now
  refusal above governs a one-shot occurrence — the same date is a spent instant without a
  recurrence rule and a live anchor with one. The anchor's month and day are read in the zone the
  event was stated in, because an anniversary is a calendar date rather than an instant.
  A **timer** carries its instant in `due_at` and never in `event_at`: `event_at` is when a thing
  happens in the world and a timer has no world event, while `due_at` is when something is owed
  and a timer is owed at its fire instant. The classify prompt states it, so the model is not
  left to guess which field a reminder belongs in.

**Delivery — digest vs push** (`interrupt_level` 0–1, persisted on the trigger so the glass
box can audit it):

- **Every trigger is pushed** ([ADR-0030](adr/0030-event-reminders-are-pushed-and-respect-the-night.md),
  [ADR-0034](adr/0034-a-recurring-reminder-rings-on-its-day.md)): a one-shot trigger and a
  recurring one go out when due whatever their `interrupt_level`, a degraded one included;
  waiting for tomorrow's digest would deliver it after the thing it is about, and a recurring
  one rings on its own day. Quiet hours still defer
  it, as below. **It is never late**: one whose event has started (`fire_at + lead_minutes`) is
  expired with a `check.trigger.expired` row instead of sent (`ReminderVerdict`).
  A reminder armed at once carries no lead but names its event in `payload.event_at`, and a
  legacy one is judged on its unit's event: both fall under the gate below (ADR-0032).
  The digest still carries a recurring row fired before ADR-0034 and waiting for it.

- **A reminder never speaks of the past** ([ADR-0032](adr/0032-a-reminder-says-what-is-true-now.md),
  `internal/core/prospection.ReminderVerdict`). One gate judges a reminder against its event when
  its trigger comes due, when the digest assembles and when Today previews it. The event is, in
  order: the payload's `event_at`; `fire_at + lead_minutes` when the lead is positive; for a
  recurring reminder, the occurrence at or after `fire_at` read in the clock's zone (`fire_at` is
  stored in UTC; a legacy row fired a week ahead and reads the occurrence after it); and, for a one-shot reminder with none of those, the event its unit holds now. One that
  names no event is never past: `lead_minutes` 0 is not an event at `fire_at`. A timed event is
  past once its instant is at or before now; a day-granular one, a recurring occurrence (at its anchor's time) or a
  date-only event (local midnight, as `reminderInstants` reads it), only from the next local
  midnight in the clock's zone, so a birthday is still reminded at 15:00 on the day. A past
  event means:
  - an armed trigger is expired (`check.trigger.expired`, reason `passed`);
  - a fired trigger that never reached the user **lapses**: `fired` to `expired`, `fired_at` kept,
    `surfaced_at` NULL (`TriggerRepo.Lapse`), recorded as `check.trigger.lapsed`, counted in the
    check report, and no longer covering a lead a re-arm would skip (`FiredForUnit` reads `fired`
    rows only).
  A recurring fired reminder from before ADR-0034 waits for the digest and lateness does not judge it (ADR-0009's
  window is a push's). A one-shot fired row is judged late, and a reminder is **superseded** when
  its payload's `event_at` differs, to the second, from its unit's current `event_at`, or when it
  names no event and its unit has since armed a one-shot reminder (a legacy row). The digest
  neither sends, carries nor lapses such a row, and Today does not count it. Superseded is judged
  before passed, so a moved row is held, not retired, while its unit's new event is ahead; once
  that is past too it has nothing to wait for and is retired as `passed`.
  **The re-plan step** (ADR-0032 point 3) runs in a pass that can deliver (a channel and a
  conversation), after the due loop and before the digest, and owns every late or superseded
  one-shot row, armed (the due loop defers it) or fired. For each unit it arms the reminders its
  current event still has ahead, by the rule a corrected date uses and carrying the unit's healthy
  armed rows, **written first** (`check.reminder.armed`, `moved`, `cancelled`), and only then
  expires the armed rows and lapses the fired ones (`check.trigger.expired`, `check.trigger.lapsed`,
  each with its `reason`). A unit the user asked to be reminded of is planned as its capture arms
  it (`prospection.FollowAsked`), at the instant it asked about (an event's `event_at`, otherwise
  `due_at`), its asked lead included, so a healthy asked row is carried, never cancelled, and a
  unit of any kind is re-planned; its catch-up is the at-once asked reminder
  (`prospection.CatchUpAsked`, refused `too_late` as at capture), owed while nothing of it is live
  and nothing sent is about that instant, for a day alone until its day ends. Its instant is
  Nooma's choice, not a time the user named, so it keeps the night rules (ADR-0031 point 6), as
  the unasked catch-up does: at once, or at quiet end when that is before the instant. A late row never counts as a healthy armed row or as sent, so a stale
  24-hour reminder beside a healthy 2-hour one leaves exactly the 2-hour one. A pass that dies
  between the two leaves the late rows un-retired and the next carries the plan, creating nothing
  twice. A unit whose every lead is behind, with nothing live and nothing sent about the event
  (`prospection.CatchUp`), is owed **one catch-up** at once, or at quiet end when that is before
  the event: id `catch-up:<unit>:<event instant UTC>:<attempt>`, `payload.catch_up`, created
  before it is recorded (`check.reminder.armed`) so two passes racing for an attempt resolve to
  one. One that fired and was never delivered lapses like any late row and the event, still ahead,
  is owed attempt n+1; one delivered, or still being delivered, covers the event. When quiet
  end is at or after the event, or a lead still ahead falls in the night with no instant left,
  nothing is sent and `check.reminder.refused` (`quiet_hours`) says so for any unit left with
  no live reminder. A date-only event is owed its catch-up until its day ends. A catch-up moved onto another instant by a correction is an ordinary reminder. A pass that cannot deliver (no channel, or a channel with no
  conversation) retires only rows whose event passed and leaves every other one-shot row as it
  found it: nothing is fired into a state it cannot leave, and an overdue armed trigger is kept,
  amending ADR-0009 (I15) — its expiry belongs to a pass that can re-plan. A channel with no
  conversation says so in one `check.delivery_failed` row per reminder per process. Today lists
  the armed one-shot reminders due within a day, so a vault that cannot speak still shows them. A dry run computes the same plan
  and writes nothing (its digest count can differ from the real pass's on a low-energy morning
  under the message bound, below). Only the digest lapses a past row, so it stays `fired` until a digest is due
  while Today and the digest ignore it. Today applies the same gate and writes nothing (I27). A
  unit a pass cannot read is judged without it for a reminder that names its own event, its late
  rows are held, and it is recorded once per unit as `check.delivery_failed`.
  **A reminder that could not be pushed is pushed again** (ADR-0032 point 2): the step
  ends by pushing every push row (one-shot, or recurring armed since ADR-0034, which the gate
  keeps deliverable while its day lasts) that fired and never reached the user and that the gate still
  calls deliverable (a night defers it, a late, superseded or past one is the step's above). A row
  this pass fired or already tried is skipped, so a reminder is tried at most once per pass, and it
  never falls back to the digest, which carries only recurring rows fired before ADR-0034. A failing
  transport writes one `check.delivery_failed` row per reminder per outage, and a send that gets
  through ends the outage. A `Surface` that finds the row already moved on is recorded
  (`check.conflict_skipped`) and skipped, never a pass abort. A message sent whose row could not be
  marked delivered fails the pass, and the process never sends it again (a restart, which forgets,
  may once more).
  **A reminder says its unit as it is now** (ADR-0032 point 4): a push and a digest line carry the
  unit's current `title`, else its current `content` unless it is dated and untitled (below; spec
  R12), and current instant in the
  clock's zone, said as a person says them (§5 step 2, ADR-0064): `Acordate: turno con el
  oculista, hoy a las 11:00.` / `Don't forget: Appointment with the optician, today at 11:00.`;
  a day alone has no time (`Acordate: tomar las pastillas, hoy.`) and a unit with no instant
  says its words alone (`Acordate: llamar a mamá.`). A unit with an `event_at` or a `due_at` and
  no title is not said by its content (ADR-0065): `Acordate: tenés algo anotado hoy a las
  22:30.` / `Don't forget: you have something noted today at 22:30.` When the pass cannot
  compute the instant (an old-style row with no lead, a recurring one with no anchor), the
  unit's own date is said: `Acordate: tenés algo anotado para el jueves 5 de noviembre.`, never
  its content. The day a pass computes for a recurring unit is the reply's, not the unit's: a
  recurring unit with an `event_at` (its anchor) and no title is `Acordate: tenés algo anotado
  hoy.`, and one with neither keeps its words (`Acordate: tomar las pastillas, hoy.`). Never a
  model call. A late push appends
  `Perdón, te llega más tarde de lo previsto.` / `Sorry, this is later than intended.` Words that
  already end in `?`, `!` or a clipped `…` get no second period. A digest line is the same words
  without the push's frame (below). A recurring one
  names its occurrence (its unit's `event_at` is an anchor); a bare date and any occurrence
  have no clock time. The reminders of one unit that a pass pushes are **one message** (a failed
  180-minute lead retried in the pass in which the 60-minute one fires), each row marked
  delivered. The text a reminder was armed with (the title the capture classified, else the
  content) is only the fallback when the unit cannot be read; a correction keeps it equal to
  what the unit says (§5 step 4).
  **The digest is worded by code too** (ADR-0064, `phrase.DigestHeader`, `phrase.DigestLineOf`,
  I59), never by a model. It opens with a morning greeting and the count of its lines (`Buen día.
  Tenés 3 cosas:` / `Good morning. You have 3 things:`; one is `Tenés una cosa:` / `You have one
  thing:`). Each line is its unit's words as stored, so a bullet keeps its capital, then its day
  as a person says it, a day alone (the digest is a morning's list, so it carries no hour):
  `• Tomar las pastillas, hoy`, `• Cumpleaños de Ana, mañana`. Today's preview, which does show
  a timed item, says its hour: `• Turno con el oculista, hoy a las 11:00`. A line for a unit
  with an instant of its own and no title is `• Algo anotado, hoy` / `• Something noted, today`
  (ADR-0065). A task due says its due day as due, `• Renovar el pasaporte, para hoy`, and past it `era para ayer` / `was due yesterday`. The check-ins asked again and the goal
  check-in keep their wording (client, 2026-10-16). The relation question follows on a line of its
  own after `Una pregunta más:` / `One more question:`. A digest with a question and nothing
  else is the greeting alone, then the question, with no "one more".
  The sentences (`phrase`: `PushFrame`, `TimerRing`, `DigestLine`, `Morning`,
  `DigestHeaderOne/Many`, `AskAgain`, `AskDone`, `OneMore`,
  `RelationQuestion`, `Late`, `SomethingYouAsked`) are in the unit's language for a push and in the
  usual language for the digest (§5, ADR-0035); the glass box stays English.
  **A digest fits one message.** Telegram refuses a message over 4096 UTF-16 units, which would
  fail every pass, so a digest that would exceed it first leaves out its check-ins asked again
  ("An open check-in closes", below), the last first, and then drops its last lines (a unit's reminders are
  one line), ends with one sentence saying how many more (`AndMore`: `Y 2 más que te cuento mañana.` /
  `And 2 more I'll tell you about tomorrow.`), and never drops
  its question. The dropped reminders stay undelivered, so tomorrow's digest carries them; only the
  sent ones are marked delivered, `DigestCarried` and the `check.digest.sent` row count only those,
  and a dropped reminder is not a held one (no `check.digest.held` row, no deferral). A dry run counts
  the lines the bound keeps in Carry's order, without the focus adjacency the real pass adds; the two
  can differ only on a low-energy morning (Carry returns its items untouched otherwise) whose kept
  lines run past the bound.

- `interrupt_level >= 0.7` → **immediate push**: a dedicated poll (the proactive_check),
  skipping cadence and gates. Quiet hours `[00:00, quiet end)` local time, quiet end the
  user's `config.quiet_hours_end` (default 07:00, read once per due scan into
  `prospection.QuietHours`): deferred and resurfacing on waking — **except a timer**. A timer's instant was set by an explicit user
  instruction at capture ("remind me in 15 min"); an inferred trigger's instant was not, and an
  inferred trigger always defers through quiet hours regardless of its own `interrupt_level`. An
  explicit instruction outranks the quiet-hours policy window; an inference does not. Mutually
  exclusive with the digest (no double delivery).
- Below that → **digest** (pull, accumulates): with a cadence, and two care gates:
  - **Cadence**: once daily, at `digest_hour` (`internal/core/prospection.DigestHour`), decided by
    the instant the last digest went out rather than by a queue — so a vault that was off for three
    days owes one digest, never three. The hour is not free: before quiet hours end, every digest
    would be born deferred and the cadence would be decorative; after, a dead window opens in which
    quiet-hours-deferred pushes have resurfaced and the digest has not, making the user's first
    morning contact the lane this design says should be rarer. The hour quiet hours end is the only
    one that is neither, and `digest_hour` is a separate knob from `quiet_hours_end_hour` with the
    relation `digest_hour >= quiet_hours_end_hour` asserted, not their present equality. A
    user's later quiet end delays the digest to it: it is due at the later of `digest_hour` and
    the user's quiet end, so it is never born deferred ([ADR-0030](adr/0030-event-reminders-are-pushed-and-respect-the-night.md)).
    **At most one digest per local date**: once today's has gone out, it is today's, whatever the
    due time was when it went out — so moving the quiet end past the hour this morning's digest
    was sent delays tomorrow's, and never sends a second one today.
    **A digest is a morning's, or none** (the client's ruling of 2026-10-16): one not out by
    `digest_cutoff_hour` (12:00 local) is skipped for the day, and what it would have carried
    waits for the next morning's. A server back at 22:55 sends no "morning digest" that night. A
    quiet end at or past the cutoff keeps the digest due for `min_digest_window_minutes` from its
    due time. A skipped digest sends and records nothing, so it counts toward nothing counted in
    digests (an item's deferrals, a question's digests, a check-in's re-asks); a check-in's
    mornings still count it, as they count a morning the vault was off.
  - if `current_state.energy` is low (recent reading), it holds back non-urgent items and only
    lets important ones through; deferred items resurface on recovery.
    **Low** is `energy < low_energy_max`, strict — this gate suppresses delivery, so the burden of
    proof is on low, and no reading at all is not low: silence is not an observation of depletion.
    **Recent** is within `energy_reading_max_age_hours`, one digest cycle, because a reading from
    two digests ago would hold items back on a day it never observed. **Important** cannot be an
    absolute cut: `focus.Priority` is homogeneous in effective weight, so a fixed threshold means
    something different in every vault. It is a relative truncation to `low_energy_digest_size`
    items by `focus.Priority` (owner ruling 4), and a trigger with no source unit — a pattern
    watcher, whose `unit_id` is NULL — has priority zero and therefore ranks last, so *"still on
    this goal, or shall we let it rest?"* is the first thing a depleted user stops being asked.
    **Anti-starvation** here is the digest's own bound, and it is a different mechanism from §3's
    `age` term, which carries the same name for the ranking. That one lifts a neglected unit's
    priority continuously; this one guarantees delivery outright after a fixed count, independent
    of rank and independent of whether energy ever recovers. It is a bound, not a delay: an item
    held back `max_digest_deferrals` times is
    carried regardless of rank, and carried *in addition to* the truncation rather than inside it —
    if it competed for the same slots, a low-ranked item could be starved by fresher ones forever,
    which is the thing the rule exists to prevent.
    **Source, for display.** An energy reading now carries `source` (`user` | `consolidation`)
    alongside `level` and `recorded_at` — §10's `current_state` columns, where `source` is already
    named. This gate (`LowEnergy`) reads only `level` and `recorded_at` and is unchanged by it.
  - **Tasks due** (the client's ruling of 2026-10-19: a dated task needs no reminder of its own,
    "el resumen alcanza"). A `task` arms nothing (ADR-0029, ADR-0030), so the digest is where its
    due date reaches the user: on the morning of its due day, a local calendar day in the user's
    zone, the digest names every live `task` whose `due_at` falls on it, as its unit's line (its
    title, else `Algo anotado` / `Something noted` (its content repeats the due day, ADR-0065), and the
    due day alone, said as due: `Renovar el pasaporte, para hoy`).
    One still live after its day is named again on the following mornings, `due_task_digest_days` mornings
    in all, and then no more. A task the user says is done in answer to the digest is closed and
    named no more (§5 step 4, ADR-0040); the bound is what stops the line of one nobody answers. A task the user asked to be reminded of
    (`remind_me`) is left out, since its own reminder speaks for it. `prospection.TasksDue`
    decides, from the units the store returns for `prospection.DueTaskWindow` and the instant.
    The tasks due lead the digest, oldest due first, and a reminder of the same unit joins its
    line; the message bound drops lines from the end, so a task due is the last line given up.
    **The care gate never holds one**: they are not Carry's candidates and take none of a
    low-energy digest's `low_energy_digest_size` slots, because a due date is the one thing a
    depleted morning must still hear about. A digest with nothing else to say is still sent for
    them. They are not reminders: the carried count and `DigestCarried` stay the day's reminders,
    and the `check.digest.sent` row adds how many tasks it named. The digest is a turn about their
    units (ADR-0036). **The capture reply says so**: such a task due on a later local day than
    the capture's (`prospection.DueDayAhead`) is answered with its day and that morning's digest
    (`Listo, anotado para el martes 20 de octubre. Te lo recuerdo en el resumen de esa mañana.`;
    `Got it, noted for Tuesday 20 October. I'll mention it in that morning's digest.`; `phrase`
    `NotedForDigest`), and with its
    hour beside the day when `due_at` was told one (`Listo, anotado para el jueves 22 de octubre a las 10:00. …`, as an
    event's reply names its time; the shape of the wire value decides, not a midnight), never a
    reminder it does not have; one due today or earlier, whose morning may be past, or with no
    date, is `Listo, anotado.`
  - TONE softens when the user is loaded: the brain passes the fact (`loaded`), the render
    layer picks the words. Urgent push is NOT softened — `Interrupt.Route() == RoutePush` is the
    one exemption to the softening above.

**An open check-in closes** (the client's ruling of 2026-10-16; `prospection.CheckinStep`). A
delivered trigger nobody answered is an open check-in, and the newest one is what an answer
reaches (§5 step 1). When a digest is due, each is judged by its **mornings**: the later local
calendar days, in the user's zone, whose digest is due by now, counted whether or not a digest
went out ("el resumen de la mañana siguiente": one pushed at 07:00 with the digest at 08:00 is
first asked the next day). One the user put off (the newest `capture.checkin.snoozed` row) is
**asked again** from the morning after the snooze, and then every later morning, put off again or
left unanswered alike, up to `max_checkin_reasks`, but only while its unit is still something to do,
re-checked at every re-ask: a `task` or a `mental_load` still `pool` or `incomplete`
(`prospection.stillToDo`, one case per kind). The morning after the last re-ask **closes** it:
`ExpireUnanswered`, `check.checkin.expired`. Any other closes at the third morning after it last
reached the user and is never asked: one nobody answered or put off, a nudge with no unit, which
has no words to ask with, a unit archived or superseded, and any other kind, an `event`
included: "cena con Juan" put off is not asked the morning after the dinner, because a reminder
never speaks of the past (ADR-0032). `Reask` restamps `surfaced_at` and counts the re-ask on the
row in the same write (`payload.reasks`), so a failure after it grants no extra re-ask;
`check.checkin.reasked` is the audit row. A check-in with no `surfaced_at` is neither asked nor closed until a
morning can decide it. One whose unit cannot be read that morning for any reason but its absence
is not asked again that morning, since asking needs the unit's words, and, when a re-ask was due
(`prospection.ReaskDue`: put off on an earlier day or asked before, under the cap), says so once a
morning (`check.checkin.reask_skipped`); its lifetime needs no unit, so it still closes on schedule and an
error that never clears cannot keep it open. A unit that is gone is no unit: its check-in only
gets the lifetime. A dry run asks and closes nothing. Quiet hours need no rule of their own: the digest
waits for them. Today does not list re-asks. The digest asks in the client's wording of 2026-10-16
(`Te pregunto de nuevo:` / `• ¿Ya está «Comprar café»?`; `Asking again:` / `• Is "Buy coffee"
done?`, `phrase` `AskAgain` and `AskDone`), naming the unit's title, else its content, now and no
instant (by then usually past), clipped like a day line, in a block after the day's items. One
digest asks at most `max_reasks_per_digest`, the longest waiting first; the rest wait for a later
morning, unasked and uncounted. The message bound below drops re-asks before the day's lines, so
re-asks never wedge a digest, and one left out also waits. The day's items and the re-asks are
counted apart: `check.digest.sent` and the carried count (the dry run's too) are the day's
reminders, and the row adds how many check-ins it asked again. A check pass stamps `surfaced_at` on
everything it sends in send order, a second apart, pushes first and then the digest's lines and
re-asks, so **a bare answer reaches the last thing the pass showed**, whichever message it was in.

**Viewing is not delivering.** `/ui`'s Today mirrors what the digest would carry if it ran right
now, computed from the same reads and the same `Carry`, except for the message bound: Today is a
page, so it lists every reminder waiting, while a digest that reaches the bound sends fewer and says
how many more wait for tomorrow. It does not list the tasks due the digest names (above). Rendering it writes nothing to the
vault: `surfaced_at` and `asked_at` are set only by the digest pass above, never by a `GET`
(I27, `docs/06-harness.md` §4). It does hold one thing in process memory: the focus it selected
(§3), which the next digest then reads. Viewing `/ui` can therefore change a later low-energy
digest's order, and which items it carries, though it still marks nothing delivered. Its lines
say what a push and the digest say: the unit's text and instant now (the armed text only when the
unit cannot be read), in the usual language (ADR-0035).

**Degradation** (owner ruling 1; `internal/core/prospection.ResolveInterrupt`,
`Interrupt.Route`): classify emits `interrupt_level` per message. A `NULL` or unparseable
reading — absent, non-finite, or outside `[0,1]` — resolves to `default_interrupt_level` (0.0,
`internal/core/prospection.DefaultInterruptLevel`), never clamped: clamping a corrupt 1.7 to 1.0
would manufacture a push out of a number core cannot vouch for. The resolution itself is marked
degraded, a fact `Interrupt` carries separately from the level it resolved to — not an invented
sentinel weight (§5.1's own warning against reading a degraded number as a claimed zero). **A
degraded classification never produces a push**, structurally rather than arithmetically:
`Interrupt.Route()` checks the degraded flag before comparing the level against the push
threshold, so the guarantee survives a future recalibration of either number, and even a
forgotten resolution — an `Interrupt` nobody explicitly built — still cannot reach push. `brain`
persists `triggers.interrupt_level` as `NULL` exactly when the resolution degraded, and as the
claimed float otherwise; the round trip is exact in both directions, so an auditor reading the
glass box can always tell a claimed 0.0 from an absent reading. This is `m3a`'s contract to
state; `m3b` implements the store-layer round trip.

**Pattern watchers buildable from day one**:

- **Goal stagnation**: a `goal`-facet belief with no related activity for
  `goal_stagnation_days` (default 21, recalibratable per user, §9) → a check-in, "¿Seguís con
  «<goal>»?" / "Still on "<goal>"?" in the user's usual language (`phrase.Goal`, I51).
  `pattern_eval` arms it as a `pattern_based` trigger that hangs off no unit, carries the
  goal's `belief_id`, and is due at the pass's instant (`fire_at` is never NULL). **The due
  scan never fires it**: it would go out alone, as a late reminder. **The morning digest asks
  it as its own item, as it asks the relation question.**
  - It is appended after the ranked items and the check-ins asked again: at most one a
    morning, the longest waiting first. When nothing else is due the message is the greeting and this question.
  - It is never asked on a low-energy morning, and waits armed for one that is not.
  - Only once the digest is sent is it fired and surfaced (`check.digest.goal_asked`), so an
    answer can reach it. Unanswered, it closes at the third morning, as ignored.
  - Today previews it, and does not list it among the upcoming reminders.
  - It is worded where it is shown, in that view's language, from the goal's own text
    (`payload.goal`). A check-in armed in Spanish is asked in English when the digest speaks
    English.

  A goal is asked at most once per
  `goal_stagnation_days`, counted from when its last check-in was armed, and after a declined
  answer only after `goal_checkin_decline_factor` (2) times that. One still open is never
  asked again on top of itself (`consolidation.GoalCheckInsDue`). Each arming is one
  `consolidate.pattern_eval.goal_checkin_armed` row. A night when a stagnant goal is not due
  writes nothing. Through M4 this watcher only logged `stagnation_found`, every night, and
  never asked. "Related activity" is read off `self_beliefs.last_reinforced_at`
  — the only column that records it — and that reading is sound only because of the phase
  order (`internal/core/consolidation.EvaluateStagnation`, §6): `derive` runs before
  `pattern_eval` in every nightly pass and refreshes `last_reinforced_at` for every belief it
  re-derives; `pattern_eval` then reads the value THIS SAME PASS already refreshed. Reversing
  the order would make every reinforced belief look stagnant one more night — this is a data
  dependency, not an arbitrary sequence.

  **A goal check-in is answered by naming it** (I50,
  [ADR-0054](adr/0054-a-goal-check-in-is-answered-by-naming-it.md), the client's ruling of
  2026-10-28). It is a `pattern_based` check-in that hangs off no unit and carries its goal's
  belief (`payload.belief_id`).
  - Beside a chat, every open goal check-in is listed in the classify prompt by position, as
    what Nooma asked and nothing else (`classify.RenderGoalList`); with none, or read alone,
    the prompt is unchanged.
  - The model answers with `goal_target`, the listed position (or `unclear`), and
    `goal_outcome`: `engaged` (still on it, or tells of doing it), `declined` ("dejala
    descansar") or `snooze` ("no por ahora"). It does so even several messages after the
    question, and the code binds only a position it listed (`classify.ReadGoalAnswer`).
  - `engaged` and `declined` close the check-in (`capture.checkin.resolved`, `nudge_engaged`
    or `nudge_declined`). `snooze` leaves it open (`capture.checkin.snoozed`, `nudge_ack`).
    Unanswered, it closes at the third morning like any unit-less check-in (`nudge_ignored`).
    The goal itself stays: declining never retires it.
  - Only its answer names a goal. The generic check-in answer (`nudge_outcome`,
    `task_checkin_outcome`) never closes a goal check-in, and a goal answer that binds is the
    message's only check-in answer. A goal is never a `referent`, so a correction, a done, a
    remind-me or leads cannot land on one.
- **Load accumulation**: open `mental_load` units ≥ `mental_load_threshold` (default 7) →
  writes a tentative hypothesis into `current_state` ("feeling loaded lately?"), the user
  confirms/denies in the next conversation; a cooldown of `load_cooldown_days` (7,
  `internal/core/consolidation.LoadCooldownDays`, chosen — unrelated to
  `mental_load_threshold`'s own coincidentally-equal 7, a duration versus a count) after a
  resolved check-in. The nudge offers to **close one loop**: it lists the open ones, the user
  picks, it gets archived (soft, recoverable). The load watcher's `current_state` row is written
  with `source = 'consolidation'`, `mood = 'loaded'` and `energy` left NULL, and its cooldown is
  anchored on the previous hypothesis's own `recorded_at` because M2 has no resolution signal
  (`m2b` §9 Q6, mapped).

## 8. Ephemeral timers — infrastructure, NOT memory

"Remind me in 15 minutes to turn off the stove" is born from the `timer` outcome of classify
and goes into its own table. **A timer is NEVER a unit**: no weight, no decay, no graph, no
belief derivation. `pending | fired | cancelled`. `action_text` is the reading's `title`, as a
trigger rings with its unit's, or its content when the model gave no title: the content carries
ISO dates, and a chat listed "Recordatorio para sacar la pizza del horno a las 12:20 del
2026-10-26." (ADR-0051). It is nullable ("remind me in 15 min" with no object → a generic
nudge, and a capture whose text could not be salvaged writes that same `NULL` rather than an
empty string). On firing, the ring is a fixed sentence built by code around the stored words
(`Es la hora: sacar la ropa.` / `Time's up: Take the clothes out.`, `phrase.TimerRing`,
[ADR-0064](adr/0064-replies-are-built-by-code.md) point 7); no model words it. Words that already
end in `?`, `!` or a clipped `…` get no second period. A ring late by
`DelayCaveat` appends `Perdón, te llega más tarde de lo que pediste.` / `Sorry, this is later than
you asked for.`, and a timer with no words says its generic nudge. `rendered_text` is no longer
written: it stays `NULL` and the column remains for old rows. Listable and cancellable from chat
and from the UI.

**What a timer is, as read**: a reminder asked for once, after a span of time counted from now
in minutes or hours ("avisame en 20 minutos que saque la pizza", "remind me in an hour"). Its
`due_at` is the local time the prompt states plus that span, and it rings AT that instant: a
timer has no lead, so nothing rings before it, and the capture reply names that one instant,
by its hour on the day it was set and by its day and hour on another ("Listo, te aviso a las 10:28.",
"Listo, te aviso mañana a las 0:20."; `phrase.TimerAt`).
The classify prompt defines the type in those terms (ADR-0033: the model reads, the code
arms); a day or a time of day named for a reminder ("mañana a las 9") is not a span, and stays
a `task` or an `event` with `remind_request`. The prompt listed `timer` as a type and never
said what one is, so "avisame en 20 minutos" came back a `task` with `remind_request`, its
trigger took the preference leads, and it rang fifteen minutes before the moment asked for.
A timer keeps §7's quiet-hours exemption: its instant was set by the user, so one that falls in
the night rings in the night.

The stored half is what capture does today: the row is written with `action_text` holding the
request as read and `rendered_text` left `NULL`, which it stays when the timer fires (nothing is
worded). A timer
that has fired but not been surfaced is a real state this table can hold, and `surfaced_at` is
what tells the two apart.

**Listed and cancelled from chat through the list the code shows**
([ADR-0051](adr/0051-timers-are-listed-and-cancelled-through-the-shown-list.md)):
- **The prompt.** Every classify prompt shows the live timers: every `pending` one, by `fire_at`
  then id, the first `max_reminder_choices` numbered with their instant and text. When none is
  set, it says so. It also says that a recall never finds a timer.
- **The reading.** The model reads `timer_request` (`none | list | cancel`) and, for a cancel,
  `timer_target` (a listed position, or `unclear`).
- **Answered first.** A request about the timers is answered before every other fork, whatever
  the reading's type, except a correction that names its unit (a unit page's form, or the API's
  `unit_id`): that message corrects the unit (I28), and lists or cancels no timer. It stores
  nothing: "¿qué temporizadores tengo?" read as a `recall`
  searched the notes.
- **A list** answers with the numbered timers, each by its hour on the day it was set and by
  its day and hour otherwise ("1) 10:20 \u2014 sacar la ropa"; the hour is `phrase.Hour`, as
  `phrase.Clock` writes it, with no leading zero). It counts those past the list, and says when
  none is set.
- **A cancel** binds only a shown position. That timer moves `pending → cancelled`, never a
  delete, and writes one `capture.timer.cancelled` row. Anything else asks "¿Cuál cancelo?" with
  the same list and cancels nothing; the answer is read with that question in the chat (§5
  step 1's follow-ups) and the list shown again. A timer that rang in between is said to be no
  longer set.

**Listed and cancelled from the UI through the same transition.** `/ui/timers` lists every
live timer, by `fire_at` then id, each at its instant in the user's zone, and says when none is
set; reading it writes nothing, and it reads `timers` alone, never units. A cancel there names
the timer by its id, is counted at its position in the live list read at that moment, and is the
chat's own cancel: `pending → cancelled`, one `capture.timer.cancelled` row naming the timer, its
instant, its position and the surface (`ui`; the chat's rows say `chat`), and no signal. A timer
that rang or was cancelled since the page was drawn is said to be no longer set, and nothing is
logged as cancelled.

## 9. Learning — the prediction-error loop

The system records how the user reacts to automatic decisions and adjusts PER USER. Two
tables: `learning_signals` (the raw record) and the tuned knobs (`relation_thresholds`,
`calibration`).

**Signals** (`signal_type` + `valence` positive/negative/neutral + target):
`correction`, `nudge_ack`, `nudge_ignored`, `nudge_engaged`, `nudge_declined`,
`belief_delete`, `belief_edit`, `relation_reject`, `relation_confirm`, `state_confirmed`,
`state_denied`. No FK to the target: the signal outlives the target's deletion (a
`relation_reject` is emitted right before the relation dies).
**The signal layer is channel-agnostic**: the same signal arrives from chat or from the UI.

**Every verdict the user gives emits its signal, on every surface it can be given from** (I47,
[ADR-0052](adr/0052-every-verdict-is-a-typed-signal.md)). The learner reads only the signals, so a
verdict that emits none teaches it nothing:

| The user… | Signal | Valence | Target | Surfaces |
|---|---|---|---|---|
| corrects a unit | `correction` | negative | unit | any capture (chat, UI, API) |
| edits a belief's text | `belief_edit` | negative | belief | UI |
| saves a belief Nooma wrote unchanged (a claim, §10) | `belief_edit` | positive | belief | UI |
| retires a belief | `belief_delete` | negative | belief | UI |
| deletes a relation, or answers "no" to its question | `relation_reject` | negative | relation | graph, Today, chat |
| confirms a relation, or answers "yes" to its question | `relation_confirm` | positive | relation | graph, Today, chat |
| answers a check-in done or engaged, or says a listed item is done (I42) | `nudge_engaged` | positive | trigger | any capture |
| answers a check-in drop or declined | `nudge_declined` | negative | trigger | any capture |
| puts a check-in off ("not yet", a bare "no") | `nudge_ack` | neutral | trigger | any capture |
| lets a check-in that reached them close unanswered | `nudge_ignored` | negative | trigger | the morning digest's close |
| confirms or denies the load hypothesis | `state_confirmed` / `state_denied` | positive / negative | — | chat |

`nudge_ack` is **neutral**: the user saw the check-in and put it off, which says neither that it
landed nor that it missed. A check-in put off and then left to close emits `nudge_ack` and then
`nudge_ignored`. A check-in that lapsed before reaching the user emits nothing, because nothing
was asked. A **timer cancel emits nothing**: a timer is infrastructure, not memory (§8), and
cancelling one judges nothing the brain decided. A signal is emitted only once its verdict's
effect has landed and its `decision_log` row is written (I12): a signal that fails then leaves a
logged verdict the learner missed, never a closed check-in with no row, which no retry could
write since nothing is open any more. `relation_reject` is the exception, emitted just before
the delete (I10). A dry run
emits nothing.

**A relation signal is typed.** It carries the relation's `relation_type`, and its context names
the relation's `created_by`, the `confidence` the user judged (before a confirm raised it) and its
`created_at`: the learner counts only Nooma's own relations, per type, and a deleted relation
leaves nothing else to read these from. Signals from before M5 carried none of it. Migration 0013
recovered each graph deletion's type, maker and confidence from its `relation.rejected` row, and
each confirm's type and maker from its still-live relation. A deletion answered in chat before M5
**cannot be recovered**: its relation is gone and its row names no type. It stays untyped, and
the learner does not count it.

**Nightly pass** (phase `learn`, incremental and idempotent via the `last_run_at` checkpoint):

- **Relation thresholds**: repeated rejections of a type (e.g. 6 of the last 8 `same_topic`)
  → raises `min_confidence_to_persist` for THAT user and THAT type (0.30 → 0.35): more
  conservative for whoever rejects, bolder for whoever accepts. Same brain, personalized. The
  rule ([ADR-0053](adr/0053-a-relation-bar-moves-one-step-on-fresh-evidence.md),
  `internal/core/learning.StepRelation`) is pure:
  - **Evidence** is the newest `relation_sample_size` (8) typed verdicts on the type's relations
    that **Nooma** made (`created_by` system or consolidation: a verdict on the user's own
    relation says nothing about how Nooma judges), made **strictly after the type's last
    change** and no later than now. Rejections and confirmations from the graph and the chat
    count alike. A relation that survived is **not** counted as approved: nothing records
    whether the user ever saw it, and viewing writes nothing.
  - `relation_verdicts_to_move` (6) rejections raise the persist bar by
    `relation_threshold_step` (0.05); as many confirmations lower it by the same step; 3 to 5
    hold. A user who only deletes, as the client does, moves it on deletions alone, and only
    up.
  - The bar stays on a hundredth within [`min_learned_persist`, `max_learned_persist`]
    ([0.20, 0.90]). A step that would leave it where it is, or move it the wrong way at a
    bound, is no change. `min_confidence_to_surface` rises to the new persist when persist
    would pass it, so the uncertain band empties rather than inverts, and learning never
    lowers it.
  - After a change the type waits `relation_cooldown_days` (7) before it is judged again, and
    the verdicts already counted are not counted again: a night of twelve deletions moves the
    bar one step. Run twice on the same vault, the rule changes nothing.
  - A type the user pinned is never written, and a bar that is not a finite number is left
    alone.
  - A relation stored under a lower bar is not deleted when its type's bar rises: it is dormant
    (§4), and it wakes if the bar falls back.

  - A bar outside [0.20, 0.90], which only a person can have set, is pulled to the nearer bound
    in a single change when the evidence points toward it, and never moved away from the range.

  The nightly `learn` slot (§6 item 9) runs the rule for every type with typed verdicts, from
  `SignalRepo.RelationVerdicts` and the type's `relation_thresholds` row. A change is written
  stamped `adjusted_at` with the pass's own instant, so the next night counts only what came
  after, and a row the user pinned (`origin = 'user'`) is refused by the store itself as well.
  Each change is one `consolidate.learn.relation_threshold` row. Its rationale says what moved
  and why ("raised the same_topic bar 0.30 → 0.35: you rejected 6 of the last 8 same_topic links
  Nooma made"). Its context carries the previous and next pair, the counts and the sample's
  signal ids, newest first.
- **Goal check-in cadence**: learns from whether the user RESPONDED (`responded_at`), not from
  whether it was delivered (`surfaced_at`) — 5 nudges with no response are 5 ignored ones.
  Systematically ignoring lengthens the interval (21 → 28 days); engaging shortens it.
  **Cooldown**: after adjusting, do not re-evaluate until the new interval has had time to
  show its effect. The rule
  ([ADR-0055](adr/0055-goal-cadence-learns-from-answers-and-an-admin-save-pins-it.md),
  `internal/core/learning.StepGoalCadence`):
  - **Evidence** is the newest five goal check-ins closed strictly after the last change: the
    `nudge_engaged`/`declined`/`ignored` signals naming a goal's `belief_id`. A snooze does not.
  - **Step.** All five ignored add 7 days to `goal_stagnation_days`; three or more engaged take
    7 off. A decline is an answer and does neither; anything else, or fewer than five, holds.
  - **Bounds and cooldown.** Within [7, 56] days; after a change it waits the new interval,
    from `learning_state.goal_calibrated_at`, stamped at the pass's instant. It is idempotent.
  - **Pin.** An Admin save pins it (`config.goal_stagnation_pinned`, client answer 6), even of
    the value in force; the learn slot never writes a pinned value, and the store refuses it too.
  - **The decline factor follows it**: after "dejala descansar" a goal waits twice the value in
    force, learned or pinned (§7).
  - Each change is one `consolidate.learn.goal_cadence` row ("raised the goal check-in
    interval 21 → 28 days: you ignored 5 of the last 5 goal check-ins") with its evidence.
- **Transparency**: a natural-language summary of what it learned and why ("I raised the
  same_topic threshold 0.30→0.35 — you rejected 6 of 8"), queryable (UI and
  API) and correctable (UI). What it learns is never a black box. `brain.LearningService`
  ([ADR-0056](adr/0056-an-undo-pins-and-a-release-starts-the-evidence-afresh.md), I53):
  - **The summary** is one sentence per learned value: each relation type's bar, then the goal
    cadence. Each is built from the structured decision rows, never from stored text, with the
    value in force and whether the user pinned it. Reading it writes nothing.
  - **Undo** restores the value before the learner's last change and pins it, because a user
    who undoes has decided (`learning.undone`). It is offered only while that change is the
    value's newest event (no undo, release or Admin save since), its value in force and not
    pinned. An Admin save of the goal days is the user's word, and its sentence says so.
  - **Release** ("let Nooma learn again") unpins a value as it stands and stamps the release as
    its last change, so the learner counts only what comes after it and waits its cooldown
    (`learning.released`). It also releases an Admin-pinned goal cadence.
  - A refusal writes nothing. Nothing is deleted: no signal, no row, no relation.
  - `/ui/learning` and `GET /learning` read the summary; undo and release are POSTs of
    `/ui/learning`, behind the cookie and the cross-origin check like every UI write.

## 10. The self-model

Beliefs about the user that feed relevance: `facet`
(`identity | value | goal | social | preference`), `topic_key` (unique per user — derived ones
use `derived/{facet}/{key}`), `content`, `confidence`, `origin`
(`seed | derived | user_stated`), `status`, `last_reinforced_at`.

- Hybrid construction: seeding at onboarding + nightly derivation + direct correction.
- **Injection into classify**: on every capture, active beliefs enter as context → personalized
  weights and λ. The cycle capture → derive → inject → capture better is THE mechanism by
  which relevance improves over time.
- Editing or deleting a belief emits a learning signal (`belief_edit` / `belief_delete`), negative:
  the belief was wrong in the user's eyes. A claim (saving a derived or seed belief unchanged) emits a
  **positive** `belief_edit`: the user kept the text, so the system derived it right.
- **`status` is `active | retired`.** Deleting a belief **retires** it (`active → retired`) and
  never removes a row (I03). A retired belief is excluded from every read of active beliefs:
  today that is derive's dedup and the stagnation check, and it will be classify injection once
  that exists (the capture path passes no beliefs to classify yet). The store refuses any
  derive write that would overwrite a retired belief or reinforce one.
- **An edit changes `content` only** and marks `origin = user_stated`; facet, confidence and
  `topic_key` are not editable. The store refuses a derive upsert over a `user_stated` (or
  `seed`) belief, so the user's text is never overwritten; derive may still reinforce it.
  Saving a belief the user does not own yet (`derived` or `seed`) with its text unchanged
  **claims** it: `origin` becomes `user_stated`, the stored text is kept byte for byte, and the
  claim is recorded and signalled like an edit. Saving a `user_stated` belief unchanged writes
  nothing. The edited text is normalised once (CRLF to LF, surrounding whitespace trimmed) and bounded at
  `MaxBeliefContentRunes` runes: an input bound on what a form may carry, not a §13
  calibration row, because it decides nothing this document governs.

**`current_state`** (the delicate facet): append-only rows with `energy` (0–1), `mood` (text),
`active`, `source` (`user` | `consolidation`). The load watcher opens it as a tentative
hypothesis; the user confirms or corrects. The append-only property is now structural at the
port — `StateRepo` has no update path. Consumers: digest cadence and tone. **Product rule**:
LOAD is cared for (observable), emotions are not interpreted. If forced to choose, keep `energy`
(capacity) and drop the mood labels.

## 11. The glass box

`decision_log`: ONE table for all modules (`action`, `rationale`, `context` JSON,
`occurred_at`). Every automatic decision with an effect is recorded with its reasoning.

- **A reminder that is not sent says why**: `check.trigger.expired` (armed) or
  `check.trigger.lapsed` (fired, never delivered), each with `reason` `passed`, `overdue` or
  `superseded`; the re-plan step's changes are `check.reminder.armed`, `moved`, `cancelled` and `refused`.
- **A rationale states what happened, never what was configured.** The distance between a
  firing and the thing it is about is measured from the two instants, not read off
  the configured lead: a trigger armed for an event an hour out fires at the capture instant, and
  a rationale saying "2 hours ahead of the event" records a gap that never existed. A table whose
  purpose is evidence must not restate settings back as observations — that is the one way this
  table can be worse than empty, because an empty one misleads nobody.
- **The trail is written in English, whatever language the reply was written in**
  ([ADR-0022](adr/0022-reply-language.md)). A rationale answers an auditor, not the person who
  sent the message — a contributor reading a bug report, a maintainer reading someone else's
  vault. A trail that followed the message would be readable only by people who speak every
  language its owner does. Where one sentence used to serve both audiences, it splits: the
  typed reason travels to the reply, and the English sentence stays here.
- **An optional field records what was read, including nothing.** A field whose absence is not
  a degradation leaves no other trace, so the value the model actually produced is written to
  `context` — empty when it produced none. The distinction is load-bearing rather than tidy:
  a field the model omitted and a field it filled with the default render the identical
  sentence and are different facts about the provider, and only one of them is worth changing
  a prompt over. This is the general form of a gap `language` produced first: a reply came
  back in the wrong language and the table could not say why.
- **A user's write through the mirror is recorded too, with the value it replaced.** A belief
  edit or retirement writes its own row (`belief.edited`, `belief.retired`). An edit records the
  previous and the new content *before* it overwrites the text, the order a correction's
  pre-image already follows ([ADR-0016](adr/0016-correction-pre-image.md)), because a belief has
  no history table; a retirement records after its status write, because nothing is overwritten
  (the row keeps its content). A claim writes the same `belief.edited` row with `claimed: true`
  and the new content equal to the previous. A change of the user's reminder preferences, or of
  one of the five admin settings (`weight_threshold`, `hysteresis_margin`,
  `goal_stagnation_days`, `mental_load_threshold`, `consolidation_enabled`), writes
  `config.updated` with the fields it changed and their values in force before and after, after
  its config write: a number or a time replaced is not text lost, and a refused or failed write
  must not leave a row asserting a change. The value in force is the default when the column was
  never set. Submitting the values already in force writes nothing, and on a vault with no config
  row submitting a default creates neither the row nor a log entry; a stored value outside what
  the runtime accepts is not in force, so submitting the value the runtime fell back to repairs
  it and is logged. A relation confirmed from the graph, or by a yes to Today's question, writes
  `relation.confirmed` after the raise, with the confidence before and after (and, for an answer,
  the question's id); one deleted from the graph, or by a no, writes
  `relation.rejected` *before* anything else, carrying the row as it was (type, strength,
  confidence, who created it) with the next values null, because once the relation is deleted
  nothing else remembers it, and a row that cannot be written stops the delete. When the write lands and its row or its learning signal cannot be
  written, the act stands and is not reported as a failure: the mirror says which part is
  missing.
- **A question about a reminder is recorded at each step** (ADR-0031, ADR-0033). Beside a
  relation's there are three kinds, `remind_when` ("¿Cuándo querés que te avise?"),
  `which_reminder` and `undo`, each with its own window (§13). At most one `remind_when` or
  `which_reminder` is open at a time: asking one closes the one it replaces as `expired`, and the
  asker writes that row, `capture.question.expired`. An undo has a slot asking never closes.
  **Reading a question never closes it**: one past its window is not returned, because a dry run
  and Today may not write (I27); a pass that may write expires it, `check.question.expired`. The
  other rows: `capture.question.asked` and `.answered`; `reminder.stopped` and `.restored` for a
  stop and its undo; `capture.reminder.unbound` for a stop that found no reminder.
- **Pull**: everything is recorded and explorable in the activity UI.
- **Push**: only the big or the uncertain is proactively mentioned (low confidence or
  high-impact decision). "Cautious to capture, selective to speak", applied to its own
  transparency — relief must not turn into an auditing chore.

**"With an effect" is the whole rule, and a refused arming is where it earns its keep.** When a
capture asks for a nudge and cannot get one — no time was given, or the time given has already
passed — the refusal is recorded, because the user asked for something and did not get it, and
nothing else about that capture leaves a trace: a timer never becomes a unit (§8), so there is no
row anywhere else to find it by. When a capture refuses to arm but persists a unit anyway — a
dated event with no date is still an event worth keeping — the unit IS the trace, and a second row
would double-count one fact. And when a kind arms nothing by design, which is most of them, there
is no decision to record at all: a row per capture saying "this was not a timer" is how a glass
box stops being read.

The rule, then, is not a list of refusals: **a refusal is recorded exactly when the capture would
otherwise leave no trace at all.** A new refusal reason, or a new kind that can arm, is covered by
that sentence without it being rewritten. A kept unit is a trace of the capture, not of why the
reminder is missing, when nothing on it says so: an event left no instant by quiet hours, and a
unit whose reminder the user asked for (`remind_me`) and did not get, each write one
`capture.arm.refused` row.

**A scan-time conflict is recorded and skipped, never fatal.** Two due scans overlapping is the
normal state of something that runs every few minutes, and the precondition that keeps them from
both acting on one row lives in the `UPDATE`'s own `WHERE` clause — the loser learns it lost by
changing zero rows. That is a decision with a consequence (a nudge this pass did not deliver, and
the reason why), so it is recorded, and the scan continues: one contended row must not cost every
row behind it. Any other failure still aborts the pass, and the asymmetry is the point — a
repository that cannot be reached at all is not a race, and swallowing it would turn a broken vault
into a scan that cheerfully reports having done nothing.

## 12. Perception (phase 2 — design reserved)

A single multi-format door: any file (image, digital/scanned PDF, DOCX, XLSX) is normalized,
extracted, and routed **by its SHAPE**, not by domain: measurement → the `measurements` store
(time series by `domain`/`metric_key`, with `ref_unit_id` pointing at a `structured_ref`
anchor unit); meaning → the cognitive fabric; doubt (confidence < 0.4) → needs-review. Derived
insights per metric: one active per metric, the previous one becomes `superseded`. Responsible
framing guardrail: it describes trends, it NEVER diagnoses. The `channel` travels as caller
data, never decided by the client request. Robustness rules already learned: never fabricate
numeric values, bias confidence downward under doubt, zip-bomb guards on office formats, page
caps.

One modality came forward to v1: a Telegram voice note is transcribed and read as typed text
(§5, ADR-0062). It is not this door. Nothing is stored but the transcript.

## 13. Calibration — numbers vs mechanisms

Initial defaults (global config; those marked ⚙ are recalibratable per user by the learning
module; those that say *user-overridable* are the user's own preferences, stored in `config`):

| Knob | Default |
|---|---|
| `max_reminder_choices` (`internal/core/classify.MaxReminderChoices`) | 5 — entries in the numbered reminder list the prompt carries, and so the highest `choice_number` or `reminder_target` position; the same bound numbers the live timers and so the highest `timer_target`, and the open goal check-ins and so the highest `goal_target` (§5 step 1, §7, §8; ADR-0033, ADR-0051, ADR-0054); chosen, a list a person can read in one message |
| `conversation_context_turns` (`internal/core/classify.ConversationTurns`) | 20 — the last turns of a chat a chat message is read in, at any age (§5 step 1, ADR-0041), and so the most items its prompt letters (`A` to `T`), the ones the newest turns name; chosen by the client (2026-10-19: "que recuerde por almacenamiento, los últimos N chats", N = 20): a morning digest and its reminders, several exchanges, and a follow-up and its question. Each turn adds at most about 330 characters to the prompt (`max_turn_runes` and its label). Too small drops the digest before the reply that answers it; too large lets old, unrelated turns sit beside a new message and grows every chat prompt |
| `max_turn_runes` (`internal/core/classify.MaxTurnRunes`) | 280 — a turn is shown clipped to it, and a clarifying question longer than it degrades (§5 step 1); chosen: a digest can be long, a question is one line on a phone |
| `max_title_runes` (`internal/core/classify.MaxTitleRunes`) | 60 — the longest title a unit keeps (§5 step 1); one line beside a date, chosen |
| `calendar_days` (`internal/core/classify.CalendarDays`) | 14 — how many days, today included, the classify context lists (§5 step 1); the furthest a bare weekday reaches is seven days out, so a week of margin |
| `weight_threshold` (archiving; `internal/core/consolidation.DefaultWeightThreshold` + `ResolveWeightThreshold`) | 0.5 |
| `incomplete_expiry_hours` (`internal/core/consolidation.IncompleteExpiryHours`) | 24 |
| `catch_up_staleness_hours` (`internal/core/consolidation.CatchUpStalenessHours`) | 24 — ADR-0009's boot catch-up gate; coincides with `incomplete_expiry_hours` above by coincidence, not by relation (a startup staleness window versus a phase's expiry window), no test ties them |
| `strengthen_gain` (`internal/core/consolidation.StrengthenGain`) | 0.10 — chosen, not derived; checked for compatibility (not entailment) against `goal_stagnation_days`'s default below |
| `connect_source_limit` (`internal/core/consolidation.ConnectSourceLimit`) | 20 — chosen; governs two phases as of `m2c` — `connect`'s own candidate search (item 4 above) and, separately, `derive`'s own fresh source selection (item 5 above, design §7.3: `derive` re-runs the identical selection over its own read rather than reusing `connect`'s, so `--phase=derive` alone behaves the same as slot 5 of a whole pass) |
| `connect_candidate_k` (`internal/core/consolidation.ConnectCandidateK`) | 5 — chosen; a separate knob from `dedup_candidate_k` below despite the identical default, per the same reasoning as `urgency_lead_days` above: one bounds capture's per-message judge calls, this one bounds connect's per-night budget |
| `title_backfill_per_pass` (`internal/core/consolidation.TitleBackfillPerPass`) | 50 — chosen: how many dated units with no title one night's `title` phase names at most (§6 item 8, ADR-0065), so the night's provider cost is bounded. A vault with hundreds of legacy units drains over a few nights, the units about to ring first; fifty is at most half of `connect`'s own per-night judge budget (`connect_source_limit * connect_candidate_k`) |
| `hysteresis_margin` (focus, relative; `internal/core/focus.DefaultHysteresisMargin` + `ResolveMargin`) | 0.05 |
| `revive_gain` (`internal/core/weight.ReviveGain`) | 0.35 |
| `weight_ceiling` (`internal/core/weight.WeightCeiling`) | 2.0 |
| `resurface_max_hops` (`internal/core/weight.ResurfaceMaxHops`) | 2 |
| `resurface_attenuation` (`internal/core/weight.ResurfaceAttenuation`) | 0.5 |
| `urgency_lead_days` (`internal/core/focus.UrgencyLeadDays`) | 7 — how far ahead a dated unit ranks as urgent; the ranking's horizon, not a reminder's |
| `urgency_max` (`internal/core/focus.UrgencyMax`) | 3.0 |
| `age_weight` (`internal/core/focus.AgeWeight`) | 0.20 |
| `age_horizon_days` (`internal/core/focus.AgeHorizonDays`) | 15 — owner ruling 10; was 30 under ruling 9 |
| `focus_adjacency_weight` (`internal/core/focus.AdjacencyWeight`) | 0.25 |
| `graph_max_neighbours` (`internal/core/graph.MaxNeighbours`) | 12 — the most related units the graph view draws around its centre (§4, ADR-0050), ADR-0019's render budget given a value; chosen: twelve labels on one ring stay apart at phone width |
| `focus_size` (`internal/core/focus.DefaultSize`) | 7 — a human attention bound, 7±2; coincides with `mental_load_threshold` below by coincidence, not by relation — no test ties them |
| λ per type (`weight_decay_rate`) | prior per type, base 0.01/day |
| Base weight when classify does not supply one | 1.0 |
| `min_confidence_to_persist` ⚙ | 0.30 |
| `relation_sample_size` (`internal/core/learning.RelationSampleSize`) | 8 — how many of a relation type's newest verdicts the learn rule reads (§9, ADR-0053); doc 02's own "6 of the last 8" |
| `relation_verdicts_to_move` (`internal/core/learning.RelationVerdictsToMove`) | 6 — how many of the sample must agree to move the type's persist bar; a majority, so one sample moves it one way only |
| `relation_threshold_step` (`internal/core/learning.RelationThresholdStep`) | 0.05 — how far one change moves the persist bar; doc 02's own 0.30 → 0.35 |
| `min_learned_persist` (`internal/core/learning.MinLearnedPersist`) | 0.20 — the lowest persist bar learning sets; chosen: below it the graph fills with what the judge barely believed |
| `max_learned_persist` (`internal/core/learning.MaxLearnedPersist`) | 0.90 — the highest persist bar learning sets; chosen: above it a type is all but switched off, which is the user's decision, not a count's |
| `relation_cooldown_days` (`internal/core/learning.RelationCooldownDays`) | 7 — how long a changed type waits before it is judged again; chosen: a week of nights for the new bar to show its effect. Coincides with `load_cooldown_days` by coincidence, not by relation |
| `min_confidence_to_surface` | 0.50 |
| `goal_cadence_sample` (`internal/core/learning.GoalCadenceSample`) | 5 — how many closed goal check-ins the goal cadence reads (§9, ADR-0055); doc 02's own "5 nudges with no response" |
| `goal_cadence_engaged_to_shorten` (`internal/core/learning.GoalCadenceEngagedToShorten`) | 3 — how many of them engaged shorten the interval; a majority, so one sample moves it one way only. Lengthening needs all five ignored |
| `goal_cadence_step_days` (`internal/core/learning.GoalCadenceStepDays`) | 7 — how far one change moves `goal_stagnation_days`; doc 02's own 21 → 28 |
| `min_goal_stagnation_days` (`internal/core/learning.MinGoalStagnationDays`) | 7 — the shortest interval learning sets; chosen: below a week a goal is nagged |
| `max_goal_stagnation_days` (`internal/core/learning.MaxGoalStagnationDays`) | 56 — the longest; chosen: past eight weeks a goal is forgotten rather than asked less often |
| `goal_stagnation_days` ⚙ (`internal/core/consolidation.DefaultGoalStagnationDays` + `ResolveGoalStagnationDays`) | 21 — learned per user since M5 within [7, 56] (§9, ADR-0055) and pinned by an Admin save (`config.goal_stagnation_pinned`); `config.goal_stagnation_days` is this knob's one schema home for the whole of M2; `ports.ConfigRepo` reads it, never `calibration`'s own generic key/value row (`m2c` spec R2.5, discharging `m2b design.md` §9 Q3). `calibration` stays unused through `m2c`, verified by a source-tree scan (`test/conformance`); it remains reserved for M5's learning module to write arbitrary future per-user knobs that have no dedicated `config` column |
| `goal_checkin_decline_factor` (`internal/core/consolidation.GoalCheckInDeclinedFactor`) | 2 — how many `goal_stagnation_days` a goal waits for its next check-in after a declined answer (§7); the client's ruling of 2026-10-28 on "ask less often" |
| `mental_load_threshold` (`internal/core/consolidation.DefaultMentalLoadThreshold` + `ResolveMentalLoadThreshold`) | 7 |
| `load_cooldown_days` (`internal/core/consolidation.LoadCooldownDays`) | 7 — chosen; unrelated to `mental_load_threshold`'s own coincidentally-equal 7 (a duration versus a count), no test ties them |
| Push threshold (`internal/core/prospection.PushThreshold`) | 0.70 — `interrupt_level >= this value` routes to push (R3.2), inclusive; gains a constant here, value unchanged |
| `default_interrupt_level` (`internal/core/prospection.DefaultInterruptLevel`) | 0.0 — fills a degraded or out-of-range `interrupt_level`; behaviourally inert below the push threshold, chosen so an audit reads "no claim was made" (design §3.4) |
| `recurrence_anchor_hour` (`internal/core/prospection.RecurrenceAnchorHour`) | 12 — derived: the local wall clock a recurring occurrence lands on when its anchor has no time of day (a row armed before ADR-0034). Not midnight, because a DST gap there normalises *backward* onto the previous calendar date (`internal/core/consolidation.NextDailyRun` records Havana mapping local 00:00 to 23:00 the previous evening), which would nudge an anniversary a day early once a year. Noon clears every transition shorter than twelve hours, and the only known longer ones delete the whole calendar date |
| `digest_hour` (`internal/core/prospection.DigestHour`) | 7 — the local hour the daily digest becomes due (owner ruling 2). Equals `quiet_hours_end_hour` today and is deliberately a separate knob: one is a delivery window's edge, the other a cadence. The asserted relation is `digest_hour >= quiet_hours_end_hour`, not their equality |
| `usual_language_window` (`internal/core/classify.UsualLanguageWindow`) | 20 — how many of the newest units with a language decide the language Nooma speaks first in (ADR-0035): enough that one capture in another language does not flip the digest, few enough that a switch is followed within days |
| `digest_cutoff_hour` (`internal/core/prospection.DigestCutoffHour`) | 12 — the local hour by which a day's digest must have gone out, or it is skipped for the day (the client's ruling of 2026-10-16) |
| `min_digest_window_minutes` (`internal/core/prospection.MinDigestWindowMinutes`) | 60 — how long a day's digest stays due at least, so a quiet end at or past `digest_cutoff_hour` (`max_quiet_end_hour` is 12) still leaves a morning digest |
| `low_energy_max` (`internal/core/prospection.LowEnergyMax`) | 0.5 — chosen: `energy` is declared on [0,1] with no calibration data behind it, and the midpoint is the only point on such a scale that is not an invention. The comparison is strict, because the gate suppresses delivery |
| `energy_reading_max_age_hours` (`internal/core/prospection.EnergyReadingMaxAgeHours`) | 24 — derived from the cadence: the digest is once daily, so its input may not be older than one cycle. Coincides with `incomplete_expiry_hours` and `catch_up_staleness_hours` by coincidence, not by relation, and no test ties them |
| `low_energy_digest_size` (`internal/core/prospection.LowEnergyDigestSize`) | 3 — half `focus_size`, by the same reading that puts `low_energy_max` at the midpoint. Declared in Go as `focus.DefaultSize / 2`, so a recalibration of `focus_size` carries it |
| `due_task_digest_days` (`internal/core/prospection.DueTaskDigestDays`) | 3 — the mornings the digest names a live task by its due date: its due day and the two after it (§7, the client's ruling of 2026-10-19); chosen inside a band: more than 1, or a task missed on its day is never named again; fewer than a week, because each morning past its day is a line the user must answer to stop (a done closes it, ADR-0040) |
| `max_digest_deferrals` (`internal/core/prospection.MaxDigestDeferrals`) | 3 — chosen inside a derived band: more than 1, or anti-starvation is a one-day delay wearing the name; strictly less than `load_cooldown_days` (7), or an item could be silenced across exactly the window in which the load watcher has stopped looking |
| `max_checkin_reasks` (`internal/core/prospection.MaxCheckinReasks`) | 2 — how many morning digests ask again a check-in the user put off; the digest after the last closes it, and a check-in nobody answered closes at that same digest, the third after it reached the user (§7). The client's ruling (2026-10-16), not a derivation |
| `max_reasks_per_digest` (`internal/core/prospection.MaxReasksPerDigest`) | 3 — how many check-ins one morning digest asks again at most, the longest waiting first; the rest wait, uncounted (§7). Chosen: a short list after the day's items, at most a low-energy digest's whole carry (`low_energy_digest_size`), and with each clipped to a day line's length it keeps the block well inside one message |
| `quiet_hours_start_hour` (`internal/core/prospection.QuietHoursStartHour`) | 0 — local hour at which quiet hours open, inclusive; **replaces the former "Quiet hours" row**, split in two because a Default cell starting with `[` fails the calibration gate's anchored numeric parse |
| `quiet_hours_end_hour` (`internal/core/prospection.QuietHoursEndHour`) | 7 — local hour at which quiet hours close, exclusive; the other half of the same split. The default of an event reminder's quiet end, user-overridable: `config.quiet_hours_end` (ADR-0030) |
| Event reminder, far lead (`internal/core/prospection.DefaultEventLeadFarHours` + `ResolveReminderPrefs`) | 24 — hours before a timed event its first reminder fires (ADR-0029). User-overridable: `config.event_reminder_leads` |
| Event reminder, near lead (`internal/core/prospection.DefaultEventLeadNearHours` + `ResolveReminderPrefs`) | 2 — hours before a timed event its second reminder fires. User-overridable, same column |
| Date-only reminder hour (`internal/core/prospection.DefaultDateOnlyReminderHour` + `ResolveReminderPrefs`) | 9 — local hour, the day before, a date-only event is reminded, and the hour a recurring occurrence of a bare date rings on its day (ADR-0034). User-overridable: `config.date_only_reminder_at`; a change does not move a recurring series already armed, which keeps the time it was captured with |
| `default_evening_reminder_hour` (`internal/core/prospection.DefaultEveningReminderHour` + `ResolveReminderPrefs`) | 22 — local hour, the evening before, an event reminder is armed at when its instant falls in quiet hours and the event is at or before quiet end (ADR-0030). User-overridable: `config.evening_reminder_at` |
| `max_quiet_end_hour` (`internal/core/prospection.MaxQuietEndHour`) | 12 — the latest quiet end a user may set; a bound on input, not a default |
| `max_event_reminder_leads` (`internal/core/prospection.MaxEventReminderLeads`) | 5 — the most reminders a user may set per timed event; a bound on input, not a default |
| `max_event_lead_days` (`internal/core/prospection.MaxEventLeadDays`) | 30 — the furthest ahead of a timed event a user may set a reminder |
| `default_remind_me_lead_minutes` (`internal/core/prospection.DefaultRemindMeLeadMinutes` + `ResolveReminderPrefs`) | 15 — minutes before a named time an asked one-shot reminder fires (ADR-0031). Overridable by `config.remind_me_lead_minutes` (1 minute to `max_event_lead_days` days) |
| `at_once_margin_minutes` (`internal/core/prospection.AtOnceMarginMinutes`) | 7 — the least time that must remain before an asked reminder's instant, or the end of its day, for an at-once arming (at least that much: 7 minutes left arms, 6 refuses); one `proactive_check_interval` (5) plus 2 minutes of slack for a pass that runs late, and `test/conformance` asserts the margin is strictly above the interval because core cannot import the scheduler |
| `ask_back_window_minutes` (`internal/core/prospection.AskBackWindowMinutes`) | 60 — how long a "¿Cuándo querés que te avise?" question stays open (§11). Chosen: the span in which a time given in the next message still answers the one that asked, and the one the phrasing set was recorded with; a longer wait lets a stray "mañana a las 10" set a reminder nobody asked for |
| `which_reminder_window_minutes` (`internal/core/prospection.WhichReminderWindowMinutes`) | 60 — how long a "which reminder?" question stays open for its number. The same hour as the ask-back, and shorter than a night's delivery, so a late "2" never stops a reminder the list no longer shows |
| `stop_undo_window_minutes` (`internal/core/prospection.StopUndoWindowMinutes`) | 10 — how long a stop can be taken back by "no, seguí" (ADR-0033). Time only: no other message or delivery closes it. Chosen: long enough for a user to read the reply and notice the mistake, short enough that a "no, seguí" later is a new request, not an undo |
| `stop_reply_window_minutes` (`internal/core/prospection.StopReplyWindowMinutes`) | 120 — how far back a delivery still counts as the reminder a bare "no me lo recuerdes más" is about. Two hours: a reminder pushed this morning is still the one in the user's mind, one from last night is not |
| `belief_reinforce_gain` (`internal/core/consolidation.BeliefReinforceGain`) | 0.10 — chosen; inherits `strengthen_gain`'s reinforcement-law argument above, no compatibility check attached (a different quantity, no fixed night count ties to it) |
| `provider_timeout` (`internal/config.DefaultProviderTimeout`; per provider `timeout:` overrides) | 60 s — how long one provider call may take before it fails as a timeout (I32). A local model on modest hardware may need more |
| `max_voice_seconds` (`internal/channels/telegram.MaxVoiceSeconds`) | 300 — the longest voice note Nooma transcribes (§5, ADR-0062); longer is refused before it is fetched. Chosen: a long thought, not a lecture, and it bounds one transcription's cost |
| `max_voice_bytes` (`internal/channels/telegram.MaxVoiceBytes`) | 5 MiB — the largest voice note downloaded; a larger one is not heard. Several times five minutes of Telegram's Opus, far inside the Bot API's 20 MB download limit and the transcription API's 25 MB upload limit |
| Semantic belief merge (`internal/core/consolidation.BeliefMergeCosine`) | 0.85 — the minimum cosine similarity at which two beliefs merge |
| Perception confidence gate | 0.40 |
| Consolidation hour (`internal/scheduler.ConsolidationHour`) — **not checked by the calibration gate, and splitting this row did not fix that.** The gate's regex matches `internal/core/…` only and never reaches `internal/scheduler`, so naming the constant here buys nothing. The row said splitting it was M3's job; M3 split it and found the diagnosis was wrong. Making it genuinely checkable means moving the hour into `internal/core`, recorded as a work unit outside M3 (owner ruling 5) | 3 — 03:00 daily |
| `proactive_check_interval` (`internal/scheduler.ProactiveCheckInterval`) — the delivery pass's cadence. **Also outside the gate's reach**, for the identical reason, and stated rather than implied. Bounded from both sides: longer, and an item deferred out of quiet hours waits past 07:00 by up to that long every morning; shorter, and a personal vault does arithmetic it has no reason to do | 5 — every 5 minutes |
| `boot_consolidation_delay` (`internal/scheduler.BootConsolidationDelay`) | 120 s |
| `trigger_staleness_hours` (`internal/core/prospection.TriggerStalenessHours`) | 6 — ADR-0009's catch-up threshold for a time_based trigger; gains a constant here, value unchanged |
| `timer_staleness_hours` (`internal/core/prospection.TimerStalenessHours`) | 3 — ADR-0009's tighter catch-up threshold for an ephemeral timer; gains a constant here, value unchanged |
| `delay_caveat_minutes` (`internal/core/prospection.DelayCaveatMinutes`) | 15 — chosen: three shipped `proactive_check` ticks (`*/5 * * * *`), so scheduler granularity never produces a caveat on its own; the relation `delay_caveat_minutes >= 3 × proactive_check period` cannot be asserted yet — `internal/config/defaults.go` declares no schedule default today — and lands as an L2 test in `m3d` #1 once the tick has a Go home |
| RRF `k` | 60 |
| `recall_top_k` | 20 |
| `recall_min_similarity` (`internal/core/recall.RecallMinSimilarity`) | 0.35 |
| `recall_window_limit` (`internal/core/recall.RecallWindowLimit`) | 20 — how many units a recall's window lists, by their instant (ADR-0048): one chat message a person reads, the same bound each recall leg has |
| RRF vector-leg weight (`weight_vector`) | 1.0 |
| RRF lexical-leg weight (`weight_lexical`) | 1.0 |
| `dedup_candidate_k` | 5 |
| `correction_referent_margin` (ratio of the top two fused scores) | 1.5 |

Exact values get calibrated with real usage; the mechanisms in this document do not.

**This table is executable.** Every row that names a constant under `internal/core/` is checked
against that constant by `test/conformance/calibration_doc_test.go`: the symbol must exist, be a
constant, and hold exactly the number written here. A row's Default column therefore leads with
its value, and any prose follows after an em dash. Rows naming no constant yet — `RRF k`,
`recall_top_k` — are not yet implemented, and each one starts being checked on the day
its row names the constant that implements it.

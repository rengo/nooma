# Tasks — remind-me-reminders, links 5-8 (`design-repeating.md`)

**Apply gate:** every named RED test below is written and watched failing for its stated reason
before its link's GREEN code. Order (P1): 5 → 6 (stop) → 7 (the first link that repeats) → 8. Old link 9 (done handling) is
deferred (client, 2026-10-14). Links 5-8 ship before 1.0 and link 4 waits until after it (client, 2026-12-02).

| Link | Impl+docs | Tests | Risk |
|---|---|---|---|
| 5 | ~220 | ~220 | Medium: a rebuild of published data |
| 6 | ~390 | ~480 | High: a durable stop through every path |
| 7 | ~380 | ~420 | High: every recurring trigger changes (P2) |
| 8 | ~300 | ~300 | High: binding without the model |

## Reconciliation, 2026-12-02 (main at b771eaf2, v0.7.2)

Client scope ruling: links 5-8 ship before 1.0; link 4 (the lead's Preferences row) is deferred
until after 1.0 and blocks none of them. Link 3 is built by its own PR (`tasks.md`). Probed on main:
none of `ReminderQuestion`, `OpenReminderQuestion`, `Dismiss`, `Restore`, `LastDeliveries`,
`ErrUnitStopped`, `reminder_stopped_at`, `occurs_at`, `Successor` or an ask-back exists, and
`pending_questions` is still migration 0004's. What changed under the plan, for every link:

- **Migration numbers are stale.** 0011 is `unit_reminder_leads`, 0012 `conversation_turns`, and the
  newest is 0016, so M2 and M3 take the next free numbers (0017 and on) when they merge; the runner's gap and duplicate test is the guard.
- **Replies are built by code** (ADR-0064, I59): every sentence these links say (the undo reply, "No
  encontré qué recordatorio cortar", the ask-back reply and its answers, the stopped-correction note)
  is a `phrase.Set` field rendered by `channels.RenderReply`, swept over both languages, with its exact
  text pinned in a test, never a model wording. The sentences of the phrasing set (`open_question.text`) are unchanged and still the ones to send.
- **Line references in the design are stale** (`capture.go:283-290`, `reminder_gate.go:80`, `reminder_step.go:41`, `correction_reminder.go:129`, doc 02 "line 767"); find the sites by name.
- **Link 3's two new arming paths** (`followAsked`, the asked branch of the preference re-arm) join link 6's guards.
- **Voice notes** (ADR-0062) reach the same classify call as typed text, so every answer these links read works by voice with no code of its own; #449's no-echo applies to a voice answer that is `chitchat`.
- **#450** (v0.7.2): `FollowAsked` keeps a live recurrence and a referent remind-me of a recurring reminder says it already does and names the next ring (`NextRing`); links 6 and 7 build on that.

| Link | Reconciled status |
|---|---|
| 5 | **Remaining in full**, with the migration number updated. The classify side it needs (`RenderReminderList`, the prompt's open-question section, the three kinds' texts) is link 1a's and is on main. |
| 6 | **Remaining in full**, with the guards of link 3 added. Nothing of the stop exists. |
| 7 | **Mostly superseded by ADR-0034** (#367, accepted 2026-10-16); see its note below. A short re-scope is owed before it opens. |
| 8 | **Remaining in full.** Its dependencies (3, 5, 6, 7) are the ones above; link 3's `FirstAsked` is the at-once arming its `when` answer needs. |

## PR 5 — `feat/question-store-widens` (D10-D13)

- The texts the phrasing set was recorded with (`testdata/llm/reminders/`, `open_question.text`) are exactly what this link must send: the `remind_when` question, "¿Cuándo querés que te avise?". A different wording is a different prompt, and the replay will not know: change the code and the cases together, then record again.

- [ ] 5.1 RED:
  - L3 `TestM2_RebuildKeepsEveryRelationQuestionAndIndex`: rows and both indexes are the same after.
  - `TestPendingQuestionVocabularyDDL`: the new kinds and resolutions, matching the column comments.
  - Contract `TestAskExpiresTheOpenReminderQuestion`: two `Ask` calls → one open.
  - `TestRelationReadsIgnoreReminderKinds`.
  - `TestLatestOpenAskedAtSpansKinds`.
  - `TestEveryReminderKindHasAWindow`: a sweep over the new kinds → each has its §13 window; `ask_back_window_minutes`, `which_reminder_window_minutes` and `stop_reply_window_minutes` all land in this link (round 3, item 3).
  - `TestUndoKindVocabularyAndWindow`: `undo` with `{unit_id, snapshot}`, resolutions `restored`/`expired`, window 10, exempt from (b), (c) and (d).
  - Round 3: `TestUndoHasItsOwnSlot` (`Ask` never expires an undo); `TestOpenReminderQuestionIsAPureRead`; `TestAskLogsTheExpiryItCauses`; `TestDryRunAndTodayWriteNoExpiry`. Stated exception: these methods get their first caller in link 6.
- [ ] 5.2 GREEN: port, sqlite, memrepo, goldens; doc 03; §11 actions; `make check-all`.

## PR 6 — `feat/remind-me-stop` (D20-D24)

- The texts the phrasing set was recorded with (`testdata/llm/reminders/`) are exactly what this link must send. Question texts (`open_question.text`): the `which_reminder` lead, "¿De cuál hablás?", then its numbered list; and the `undo` reply, "Listo, no te lo recuerdo más: <title> — <date>. (Si fue un error, decime «no, seguí».)". **The candidate list format is pinned too**: each entry is `RenderReminderList`'s "<n>) <title or content> — <when>", with `<when>` written by `phrase.For(lang).Time` ("jue 15 oct, 10:00", with the comma) for an instant and `.Date` ("vie 16 oct") for a whole day, and `TestReminderPhrasingSetListsAreWhatThePhraseRendererWrites` fails if either changes. A different wording or format is a different prompt, and the replay will not know: change the code and the cases together, then record again.

- **The answers this link reads are `type: chitchat`** (link 1b's set expects it for the undo and `which_reminder` answers), and capture's chitchat fork returns before anything after it (`internal/brain/capture.go`, the `KindChitchat` branch). This link reads `reminder_intent: keep` and `question_answer: choice` before that fork, beside the check-in resolution.

- [ ] 6.1 RED, the stop reading (ADR-0033), replayed from the phrasing set (link 1a):
  - "no me lo recuerdes más", "listo, no me lo recuerdes más", "don’t / don't / dont remind me anymore" → `reminder_intent: stop`; "no me recuerdes la clave" → `none`.
  - `TestStopIntentDegradedTakesNoAction`: `reminder_intent` with an unknown value → degraded, nothing stopped, plain capture.
  - `TestI38_StopUndoWithinTenMinutes`: stop, then "no, seguí" at +9 min → tombstone cleared, `reminder.restored`, re-armed without an at-once reminder; at +11 min → nothing (P6).
  - `TestI38_ModelNeverNamesAReminder`: a recorded response with an extra `reminder_id` field → ignored; binding by D22 only.
- [ ] 6.2 RED, the I38 row:
  - `TestI38_StopStopsTheChosenReminder`: two asked reminders in the list; the model's `reminder_target: 2` → only the second is stopped.
  - `TestI38_StopIsDurableAgainstCorrection`: stop, then a date correction → nothing armed (item 3).
  - `TestI38_StopIsDurableAgainstRePlanAndPreferences`: #344's re-plan (`replanUnit`) and a lead change → nothing armed.
  - `TestI38_StopWinsTheRaceWithReArm`: a guarded insert after the tombstone → `ErrUnitStopped`.
  - `TestI38_AmbiguousStopAsksWhich`: answer "2" → the second is stopped.
  - `TestI38_ABirthdayCanBeStopped` (P1).
  - `TestI38_IntentConsumedMessageSkipsCheckIn`: "no me recuerdes más" with an unasked check-in open → the check-in is untouched (item 9).
  - Round 3: `TestI38_StopThenRemindWhenThenKeepRestoresTheStop` (stop, `remind_when` at +2 min, "no, seguí" at +4 → the stop is undone); `TestI38_TwoStopsTwoKeeps` (the most recent first); `TestI38_StopAndRequestTogether` (both happen, and the reply names both); `TestStopCandidateOneBoundedByTheWindow`; `TestI38_StopToATaskCheckinBindsThatUnit`; `TestDigestPathStoppedUnitIsLapsedNotKept`; `TestDigestPathUnreadableUnitIsHeldNotKept`; `TestPlanUndo_ArmedRowAfterACrashIsKeptAsIs`.
  - `TestI38_StoppedBirthdayNotCarriedByTheDigest`: a digest-routed birthday, fired, stopped before the digest → not carried, lapsed `stopped` (round 2, item 1).
  - `TestI38_CrashAfterTombstoneSendsNothing`: the tombstone is written, then the pass aborts before the dismissals; the next due scan and the digest → nothing sent.
  - `TestI38_BirthdayInTheListCanBeChosenADayLater`: an armed recurring birthday is a candidate; `reminder_target` naming it → stopped.
  - `TestI38_UnreadableUnitHoldsTheRow`: `ByID` fails → `Defer`, not sent; a missing unit → judged as usual (round 3, item 2).
  - `TestI38_StopCheckReadsTheUnitForEveryRow`: a recurring row and a lead row of a stopped unit → `LapseStopped`.
  - `TestI38_WhichListCappedAtFiveByNextFireTime`: 12 birthdays → 5 options, ordered by next fire time; `TestI38_SixthCandidateIsAStatedLimit` (round 3).
  - `TestI38_ReAskAfterStopIsANewUnit`: stop, then "recordame tomar pastillas todos los días a las 9pm" → a new unit is armed and the reply says when; the old unit stays stopped (P6).
  - `TestI38_AskedMessageClassifiedCorrectionIsANewCapture`: the model says `correction` for an asked re-ask → no correction fork; a new unit (round 3, minor).
  - `TestI38_CorrectionOfStoppedUnitAppliesEditKeepsStopped`: the date is corrected, nothing is armed, `correction.reminder.refused` (`stopped`), and the reply says it stays stopped (PM).
  - `TestEveryCreateCallerSkipsErrUnitStopped`: an AST sweep of `brain` (item 6).
  - `TestI38_ConsumedRelationAnswerExpiresOlderRemindWhen`: `remind_when`, then a newer relation question, then "sí" → the relation is answered and `remind_when` expired; a later "no" → no daily (item 7).
  - `TestI38_NewerDeliveryExpiresWhichReminder`: `which_reminder` asked, then a push delivered, then "2" → nothing stopped (item 13).
  - `TestI38_CheckinAfterRemindWhenOwnsTheNo`: `remind_when` seeded through `Ask`, then a check-in delivered, then "no" → the check-in is resolved, `remind_when` is still open, and no daily is made (A-W7).
  - `TestListoOnAnAskedDeliveryResolvesItLikeM3`: done is deferred, so "listo" engages the newest delivered check-in, asked or not, exactly as M3 does (round 3).
  - Undo (Q1, Q2): `TestI38_StopUndoRecurringKeepsRecurringAt2100`; `TestI38_StopUndoDayOnly`; `TestI38_StopUndoLapsedFiredRowIsRecreated`; `TestI38_UndoThenNextScanSendsNoDouble`; `TestI38_UndoDropsARowThatPassedAndSaysSo`; `TestI38_StraySeguiRestoresNothing`; `TestRepairSkipsAUnitWithAnOpenUndo`.
  - Binding (Q3, Q5, Q6): `TestI38_StopWithNoCandidateSaysNotFoundAndStoresNothing`; `TestChoiceOutsideTheListIsRefused` (`choice_number` 4 with 3 options → nothing bound, the question stays open); `TestI38_QuestionAnswerNotCoercedIntoNudge`; `TestI38_KeepWithNoOpenUndoDoesNothing`; `TestI38_BareListoKeepsM3Behaviour` ("listo" reads `none` and resolves an open task check-in; no reminder is touched; done handling deferred); `TestI38_TargetUnclearAsksWhich`; `TestI38_TargetOutOfRangeAsksWhich`; `TestI38_SingleCandidateStillNeedsTheModelsChoice`; `TestI38_StopAnUnaskedEventPushJustReceived` (its remaining leads dismissed); `TestI38_TieInsideOneUnitIsOneCandidate`; `TestI38_StopReplyAndOptionsUseTitleAndDate`.
  - Mechanics: `TestI38_ExplicitReferentStopRunsAboveTheCorrectionFork`; `TestOpenReminderQuestionExpiresAtRead`; `TestResolveIsCompareAndSet`; `TestStopToleratesADismissConflict`.
  - Round 2: `TestI38_UnboundListoWithOpenCheckinResolvesTheCheckin` (zero candidates); `TestI38_UnboundNoYaNoResolvesTheNudge`; `TestI38_DoneReadingFallsThroughToTheM3Resolvers` ("listo" on a delivered reminder resolves it as M3 does; done handling is deferred); `TestI38_StopAt2058UndoAt2103DailyRingsTomorrowAt2100`; `TestRepairHealsADismissedRootOfAnUnstoppedUnit`; `TestI38_BareSiDoesNotUndo`; `TestI38_StopReplyEndsWithTheUndoHint`; `TestUndoIsOneTransactionAgainstAConcurrentReplan`; `TestUndoWindowIgnoresANewerDelivery`; `TestStopCandidateOrder` (last delivery, asked, then by next fire).
  - `TestI38_ExplicitReferentBindsTheStop`: a UI or API stop with `unit_id` → that unit, even with other candidates.
- [ ] 6.3 RED, precedence (D24), one per pair:
  - `TestPrecedence_RemindWhenNewerThanRelation_NoGoesToRemindWhen`;
  - `TestPrecedence_RelationNewerThanRemindWhen_NoGoesToModel`;
  - `TestPrecedence_UndoVsRelation`;
  - `TestPrecedence_WhichReminderVsRelation_TwoIsAnOption`;
  - `TestPrecedence_NewReminderQuestionExpiresTheOlder` (each reminder-kind pair);
  - `TestPrecedence_TieOrderByKind`.
  - `TestPrecedence_StopSkipsTaskCheckin`, `…StateCheckin`, `…RelationCheckin`; `TestPrecedence_StopWithRelationRejectedDeletesNoRelation` (Q9).
- [ ] 6.4 RED L3 contract: `TriggerRepo.Dismiss` armed → dismissed, any other status → conflict; `LastDeliveries` returns every tied row; guarded `Create`. The I03 sweep stays green. The link-6 tests seed open questions through `PendingQuestionRepo.Ask`.
  - Contract (round 3): `TestRestoreContract` (dismissed→armed only); `TestUndoStopContract`; `TestUndoStopRollsBackOnAMidTransactionFailure`; `TestUndoStopRefusesWhenTheTombstoneChanged`; `TestUndoStopTreatsErrTriggerExistsAsDone`.
- [ ] 6.5 GREEN: M3, the guards on every arming path, the reply; the I38 row in doc 06 §4; the `stopped` lapse reason in doc 02 §7/§11 and doc 03; doc 02 §5; doc 07; `make check-all`.

## PR 7 — `feat/recurring-rearm` (D30-D35)

**Re-scope owed before this link opens.** Its premise, "a fired recurring trigger is never
re-armed" (design-repeating §1, first row), was made false by ADR-0034 (#367): a row's firing or
expiry arms the next occurrence in the same write (`TriggerRepo.Rearm`, `prospection.Rearmed`,
`checkRunner.leave`), the anchor carries a time of day (`Anchor.At`), a recurring row rings on its
occurrence with no 7-day lead, and every recurring row is pushed (`pushed`). So, **stale and not to be
built**: D32 and D33 (`LegacyOccurrence`, `Successor`, the clamp floor, the `occurs_at` payload key, which
exists to tell an occurrence from a clamped `fire_at`), D34's create-before-fire and its
`RecurringRoots` repair (one write replaces both; ADR-0034 point 5 leaves series fired earlier
silent), and with them the 7.1 `TestSuccessor_*` and `TestLegacyOccurrence_*` cases, `TestAnchorTimeRoundTrip`
and `TestNextOccurrenceUsesAnchorTime` (anchor time exists), `TestI36_RecurringReArmsOnFire`/`OnExpire`,
`TestI36_CrashBetweenCreateAndFire`, `TestI36_RepairArmsAFiredRootWithNoSuccessor`,
`TestI36_SuccessorIdIsRootNotGrowing`, `TestRecurringRootsLatestStatus`, `TestCheckReportCountsReArms`
and `TestDryRunCreatesNoSuccessorAndNoRepair` as written (the re-arm's own coverage is ADR-0034's, I17).
`TestRouteTrigger_AskedRecurringIsPushed` holds already for the same reason.
Done by #450 and ADR-0034: `TestI36_CorrectingAnAskedRecurrenceMovesItsTime` and
`TestI36_BirthdayCorrectionKeepsOccursAt` (a correction re-anchors by rule; `TestFollowAsked_ARecurringReminderStaysRecurring`,
`TestI40_AMoveOfARecurringReminderReanchorsIt`).
**Still owed, the real link 7:** an asked `task` or `event` carrying a rule becomes the recurring
row (`TestArmAsked_AnAskedRepeatingTaskOrEventIsTheOneShotUntilLink7` is inverted; D31; `TestI36_AnAskedRecurrenceIsARecurringTask`); the
recurring row carries `asked` and `night_exempt`, and the gate judges an asked recurring row by
lateness alone, so "todos los días a las 06:30" rings through the night and a 23:00 occurrence
delivered after midnight is not dropped as `passed` (`TestGate_AskedRecurringJudgedByOccursAt`, rewritten on `fire_at` as the occurrence;
`TestGate_UnaskedRecurringJudgedByOccursAtDayGranular` keeps main's rule and needs no change);
`TestI36_StoppedRecurringGetsNoSuccessor` (with link 6's guard on `Rearm`) and
`TestI36_ArchivedRecurringKeepsReminding`, `TestI36_RecurringRendersItsOccurrence`, still unprobed:
probe them first, since they may already hold. Estimate after the re-scope: about a third of the 380 lines below.

- [ ] 7.1 RED L1 prospection:
  - `TestSuccessor_DailyNamedTimeInMinusThree`: 21:00 at -03:00 (UTC is the next day) → the next day 21:00 local, never 18:00 (item 1).
  - `TestSuccessor_WeeklyAndMonthlyLocalDayBoundary`: a Sunday 22:00 at -03:00 → Sunday, not Monday.
  - `TestSuccessor_DSTSpringForward` and `TestSuccessor_DSTFallBack` (America/New_York, 02:30 and 01:30 daily): one per local day, no skip, no repeat.
  - `TestSuccessor_AfterOutageIsAfterNow`: three days off → the first occurrence after now.
  - `TestSuccessor_UnaskedDailyNoBurst`: a clamped daily with a 7-day lead → successive `fire_at`s are one day apart, never two the same day (item 11).
  - `TestLegacyOccurrence_ProvablyUnclampedYearly`: a yearly row whose local `fire_at` + 7 calendar days is the anchor day at 12:00 → that instant, with the zone at -03:00 so UTC hours would miss it (round 3, item 5).
  - `TestLegacyOccurrence_ClampedThenCorrectedFallsBack`: `fire_at` moved before this link, `created_at` unchanged → `NextOccurrence(fire_at)`; the occurrence is written back on first touch.
  - `TestSuccessor_RefusesNilAnchor` → `ErrNoAnchor`; the pass goes on (item 11).
  - `TestSuccessor_ClampedDailyNoSecondFireOnDayOne`: a daily captured at 10:00 for 12:00 (clamped, fired 10:00) → the successor is not before 00:00 the next local day (round 3, item 8).
  - `TestRouteTrigger_AskedRecurringIsPushed`: degraded interrupt → push (round 3, item 9). `TestGate_AskedRecurringIsNotWaiting`: a fired asked recurring row → not `Waiting`, judged as a push.
  - `TestGate_AskedRecurringJudgedByOccursAt`: an asked night-exempt daily, `occurs_at` 06:30, quiet end 08:00 → at 06:30, `about` is `occurs_at` (not `NextOccurrence(fire_at)`) and `Deliver`, never `passed` nor `Defer`; at 12:31 → `Stale` `overdue` (6 h from `fire_at`); an asked "No" daily at 09:00 with quiet end 10:00 → `Defer` until 10:00. An asked night-exempt daily at 23:00, checked the next day: at 00:30 → `Deliver` (not `passed`, not `Defer`); at 05:01 → `Stale` `overdue`. This kills the mutation "asked rows keep main's midnight rule".
  - `TestGate_UnaskedRecurringJudgedByOccursAtDayGranular`: an unasked birthday row with `occurs_at` 10-20 12:00 → not passed at 23:59 on 10-20; `passed` from 10-21 00:00 local; `Waiting` when fired.
  - `TestAnchorTimeRoundTrip`, `TestNextOccurrenceUsesAnchorTime`.
- [ ] 7.2 RED, I36 recurring:
  - `TestI38_UndoAfterACorrectionReplansFromTheUnit`: stop a daily at 21:00, correct it to 22:00, undo → it rings at 22:00, and the reply says 22:00 (round 3).
  - `TestI36_AnAskedRecurrenceIsARecurringTask`: "todos los días a las 9pm" → a `task`; the row has `occurs_at` 21:00 and `night_exempt`.
  - `TestI36_RecurringReArmsOnFire` and `TestI36_RecurringReArmsOnExpire` (stale >6 h, and `passed`).
  - `TestI36_CrashBetweenCreateAndFire`: create succeeds, fire is not reached; the next pass → `ErrTriggerExists` and one fire, no double.
  - `TestI36_RepairArmsAFiredRootWithNoSuccessor`.
  - `TestI36_SuccessorIdIsRootNotGrowing`.
  - `TestI36_CorrectingAnAskedRecurrenceMovesItsTime`: 21:00 → 22:00; anchor 22:00, `asked` kept (item 4).
  - `TestI36_RecurringRendersItsOccurrence`: `About` is `occurs_at`, not the unit's first date (item 14).
  - `TestI36_ArchivedRecurringKeepsReminding`.
  - `TestI36_StoppedRecurringGetsNoSuccessor`.
  - `TestI36_BirthdayReArmsYearlyOnce` (P2).
  - `TestI36_BirthdayCorrectionKeepsOccursAt`: a corrected unasked recurring row → `occurs_at` is the new occurrence (item 12).
  - `TestI36_CorrectedLegacyClampedRowIsNotLate`: a clamped legacy daily, corrected → `occurs_at` written, the successor is not 7 days late (item 11).
  - `TestRecurringRootsLatestStatus` (L3, by id prefix); `TestCheckReportCountsReArms` (I12); `TestDryRunCreatesNoSuccessorAndNoRepair`.
- [ ] 7.3 GREEN: `LegacyOccurrence`, `RecurringRoots`, `RouteTrigger`'s asked branch, the gate rule (design-repeating D30); doc 03 (anchor `hour`/`minute`, the `occurs_at` key); doc 02 §11 (`check.trigger.rearmed`); doc 02 §7 "Recurrence" (the re-arm becomes true; P2 stated as a change); doc 07; corpus case `classify-task-remind-me-daily-pills.json`; `make check-all`.

## PR 8 — `feat/remind-me-ask-back` (D40-D43; needs links 3, 5, 6, 7)

- The texts the phrasing set was recorded with (`testdata/llm/reminders/`, `open_question.text`) are exactly what this link must send: the `remind_when` question, "¿Cuándo querés que te avise?". A different wording is a different prompt, and the replay will not know: change the code and the cases together, then record again.

- **An answer to `remind_when` is `type: chitchat`** (link 1b's set expects it, so the answer stores no unit of its own), and capture's chitchat fork returns before arming (`internal/brain/capture.go`, the `KindChitchat` branch). This link reads the answer's `question_answer` and `due_at` before that fork, beside the check-in resolution, or a "mañana a las 8" sets nothing.

- [ ] 8.1 RED, the answer reading, replayed with `remind_when` open in the prompt:
  - "mañana a las 10", "en 1 semana", "in 2 hours" → `question_answer: when` with an instant; "mañana llamo a Juan" → `none` (a new capture).
  - "no", "no, gracias", "nope" → `no`; "no sé" → `none`.
  - `TestAnswerWhenWithoutInstantAsksCuando`: `when` with no instant → "¿Cuándo?".
  - `TestBuildPromptShowsOpenQuestionOnlyWhenOpen`.
- [ ] 8.2 RED, I38 ask-back:
  - `TestI38_NoDayNoTimeAsksBack`: the reply, and the question asked.
  - `TestI38_ATimeAnswerSetsTheReminder`: a note gets `due_at`, armed 15 min before.
  - `TestI38_ATimeAnswerAlreadyLateRemindsAtOnce`: "hoy 20:10" at 20:00 → at once (item 13).
  - `TestI38_AnswerWithNoInstantAsksCuando`: nothing written; the question stays open.
  - `TestI38_NoMakesItDailyFromDateOnlyAtCopied`: `DateOnlyAt` 08:30 → "…todos los días a las 08:30"; a later pref change → it does not move (item 19).
  - `TestI38_NoAfterTheHourStartsTomorrow`.
  - `TestI38_AnUnrelatedMessageIsNotAnAnswer`: the question expires; the message is captured.
  - `TestI38_ScanExpiresAStaleQuestion`: `check.question.expired`; the unit is kept with no reminder.
  - `TestI38_AnswerReplyNamesWhatItDid`; `TestI38_AnswerReplyStatesTheRealRingTimeInQuietHours` (`DateOnlyAt` 06:00, quiet end 08:00 → "…a las 08:00"). There is no answer undo (PM).
- [ ] 8.3 GREEN; doc 02 §5; doc 07; `make check-all`.

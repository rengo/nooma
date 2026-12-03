// Package conformance — see test/conformance/doc.go for the package contract.
package conformance

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/ports"
	"github.com/rengo/nooma/test/support/memrepo"
)

// TestEveryReminderKindHasAWindow sweeps the question kinds (design-repeating
// D12): every kind that is not a relation has rules with a window, and that
// window is the §13 row it names. A kind added to the vocabulary without its
// window fails here rather than staying open for ever.
func TestEveryReminderKindHasAWindow(t *testing.T) {
	section13 := map[ports.QuestionKind]time.Duration{
		ports.QuestionKindRemindWhen:    time.Duration(prospection.AskBackWindowMinutes) * time.Minute,
		ports.QuestionKindWhichReminder: time.Duration(prospection.WhichReminderWindowMinutes) * time.Minute,
		ports.QuestionKindUndo:          time.Duration(prospection.StopUndoWindowMinutes) * time.Minute,
	}
	reminderKinds := 0
	for _, kind := range ports.AllQuestionKinds() {
		rules, ok := prospection.ReminderQuestionRules(string(kind))
		if kind == ports.QuestionKindRelation {
			if ok {
				t.Errorf("a relation question has reminder rules %+v: its expiry is the digest's", rules)
			}
			continue
		}
		reminderKinds++
		if !ok || rules.Window <= 0 {
			t.Errorf("question kind %q has no window (%+v, %v): it would stay open for ever", kind, rules, ok)
			continue
		}
		if want, named := section13[kind]; !named || rules.Window != want {
			t.Errorf("question kind %q has window %v, want the §13 row's %v (named: %v)", kind, rules.Window, want, named)
		}
	}
	if reminderKinds != len(section13) {
		t.Errorf("%d reminder kinds in the vocabulary, %d with a §13 window", reminderKinds, len(section13))
	}
}

// TestUndoKindVocabularyAndWindow: an undo is a vocabulary member that closes
// as restored or expired, lives stop_undo_window_minutes (10), and is exempt
// from every early expiry the other kinds have (D12 (b), (c) and (d)): only
// its window closes it.
func TestUndoKindVocabularyAndWindow(t *testing.T) {
	hasKind := false
	for _, k := range ports.AllQuestionKinds() {
		hasKind = hasKind || k == ports.QuestionKindUndo
	}
	resolutions := map[ports.QuestionResolution]bool{}
	for _, r := range ports.AllQuestionResolutions() {
		resolutions[r] = true
	}
	if !hasKind || !resolutions[ports.QuestionRestored] || !resolutions[ports.QuestionExpired] {
		t.Fatalf("undo vocabulary: kind %v, resolutions %v; want the undo kind and restored and expired", hasKind, resolutions)
	}
	rules, ok := prospection.ReminderQuestionRules(string(ports.QuestionKindUndo))
	if !ok || rules.Window != 10*time.Minute {
		t.Errorf("undo rules = %+v, %v; want a 10 minute window", rules, ok)
	}
	if rules.ExpiresOnOtherMessage || rules.ExpiresOnNewerDelivery {
		t.Errorf("undo rules = %+v: only time may close an undo, whatever else is said or delivered", rules)
	}
	for _, k := range []ports.QuestionKind{ports.QuestionKindRemindWhen, ports.QuestionKindWhichReminder} {
		if r, _ := prospection.ReminderQuestionRules(string(k)); !r.ExpiresOnOtherMessage {
			t.Errorf("%s does not expire on another message (%+v): a stray reply would answer it", k, r)
		}
	}
}

// TestDryRunAndTodayWriteNoExpiry: a reminder question past its window is
// hidden from the reads, never closed by them, so a dry run of the due scan and
// Today (which may not write, I27) leave it unresolved and log no expiry. Only
// a caller that may write expires it. Their first such caller is link 6's;
// this holds the line before it exists.
func TestDryRunAndTodayWriteNoExpiry(t *testing.T) {
	ctx := context.Background()
	asked := time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC)
	now := asked.Add(3 * time.Hour) // past both 60 minute windows and the 10 minute undo window

	questions := memrepo.NewPendingQuestions()
	for _, q := range []ports.ReminderQuestion{
		{ID: "q-when", Kind: ports.QuestionKindRemindWhen, UnitID: "u-1"},
		{ID: "u-1", Kind: ports.QuestionKindUndo, UnitID: "u-1", Options: `{"unit_id":"u-1"}`},
	} {
		if _, err := questions.Ask(ctx, q, asked); err != nil {
			t.Fatal(err)
		}
	}
	log := memrepo.NewDecisionLog()
	units, cfg, rels := memrepo.NewUnits(), memrepo.NewConfig(), memrepo.NewRelations()

	if _, err := brain.NewCheckService(fixedClock{now: now}, memrepo.NewTriggers(), memrepo.NewTimers(), &counterIDs{}, log,
		nil, units, memrepo.NewState(), nil, "12449194", questions, nil, nil, rels).Check(ctx, brain.CheckRequest{DryRun: true}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	today := brain.NewTodayService(fixedClock{now: now}, units, cfg, memrepo.NewState(), memrepo.NewTriggers(), questions, log,
		brain.NewFocusKeeper(units, cfg, rels), rels)
	if _, err := today.Today(ctx); err != nil {
		t.Fatalf("Today: %v", err)
	}

	if open, err := questions.OpenReminderQuestion(ctx, asked.Add(time.Minute)); err != nil || open == nil || open.ID != "q-when" {
		t.Errorf("q-when = %+v, %v after a dry run and Today; it must still be open (read from when it was asked)", open, err)
	}
	if undos, err := questions.OpenUndos(ctx, asked.Add(time.Minute)); err != nil || len(undos) != 1 {
		t.Errorf("undos = %+v, %v after a dry run and Today; want the one still open", undos, err)
	}
	rows, err := log.Since(ctx, asked, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.Contains(string(r.Action), "question.expired") {
			t.Errorf("a dry run or Today logged %s: expiry is for callers that may write", r.Action)
		}
	}
}

// TestReminderQuestionActionNamesAreTheDocumentedOnes pins the spelling of the
// six rows (doc 02 §11): the vocabulary sweep compares constants with
// constants, so a respelled row would pass it and orphan every row already
// written under the old name.
func TestReminderQuestionActionNamesAreTheDocumentedOnes(t *testing.T) {
	for got, want := range map[ports.DecisionAction]string{
		ports.ActionCaptureQuestionAsked:    "capture.question.asked",
		ports.ActionCaptureQuestionAnswered: "capture.question.answered",
		ports.ActionCaptureQuestionExpired:  "capture.question.expired",
		ports.ActionCaptureReminderUnbound:  "capture.reminder.unbound",
		ports.ActionReminderStopped:         "reminder.stopped",
		ports.ActionReminderRestored:        "reminder.restored",
	} {
		if string(got) != want {
			t.Errorf("action %q, want %q", got, want)
		}
	}
}

package repocontract

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rengo/nooma/internal/ports"
)

// rq builds a reminder question fixture.
func rq(id string, kind ports.QuestionKind) ports.ReminderQuestion {
	return ports.ReminderQuestion{ID: id, Kind: kind, UnitID: "unit-" + id, Options: `{"unit_ids":["a","b"]}`}
}

// RunReminderQuestions runs the reminder half of the ports.PendingQuestionRepo
// contract (design-repeating D11, D12) against a fresh implementation built by
// newRepo for every subtest. It shares RunPendingQuestionRepo's harness so a
// relation question can sit beside the reminder ones.
func RunReminderQuestions(t *testing.T, newRepo func(t *testing.T) PendingQuestionHarness) {
	t.Helper()
	ctx := context.Background()
	at := pendingQuestionNow

	t.Run("Ask round trip through OpenReminderQuestion", func(t *testing.T) {
		repo := newRepo(t)
		if got, err := repo.OpenReminderQuestion(ctx, at); err != nil || got != nil {
			t.Fatalf("OpenReminderQuestion on an empty store = %+v, %v; want nil, nil", got, err)
		}
		expired, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRemindWhen), at)
		if err != nil || expired != nil {
			t.Fatalf("Ask = %+v, %v; the first question replaces nothing", expired, err)
		}
		got, err := repo.OpenReminderQuestion(ctx, at.Add(time.Minute))
		if err != nil || got == nil {
			t.Fatalf("OpenReminderQuestion = %+v, %v; want the question", got, err)
		}
		want := ports.AskedReminderQuestion{ReminderQuestion: rq("q-1", ports.QuestionKindRemindWhen), AskedAt: at}
		if *got != want {
			t.Errorf("OpenReminderQuestion = %+v, want %+v", *got, want)
		}
	})

	t.Run("Ask refuses a relation question", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRelation), at); !errors.Is(err, ports.ErrNotAReminderQuestion) {
			t.Errorf("Ask(relation kind) = %v, want ErrNotAReminderQuestion", err)
		}
		if _, err := repo.Ask(ctx, rq("q-2", ports.QuestionKind("nonsense")), at); !errors.Is(err, ports.ErrNotAReminderQuestion) {
			t.Errorf("Ask(unknown kind) = %v, want ErrNotAReminderQuestion", err)
		}
	})

	// D11: at most one non-undo reminder question is open at a time.
	t.Run("TestAskExpiresTheOpenReminderQuestion: two Ask calls leave one open", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-first", ports.QuestionKindRemindWhen), at); err != nil {
			t.Fatal(err)
		}
		expired, err := repo.Ask(ctx, rq("q-second", ports.QuestionKindWhichReminder), at.Add(5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if expired == nil || expired.ID != "q-first" || expired.Kind != ports.QuestionKindRemindWhen || !expired.AskedAt.Equal(at) {
			t.Fatalf("Ask returned %+v as the question it replaced, want q-first as it was asked, so the caller can log the expiry", expired)
		}
		open, err := repo.OpenReminderQuestion(ctx, at.Add(6*time.Minute))
		if err != nil || open == nil || open.ID != "q-second" {
			t.Fatalf("OpenReminderQuestion = %+v, %v; want q-second only", open, err)
		}
		// The replaced one is closed, as expired: nothing else can close it now.
		if err := repo.Resolve(ctx, "q-first", ports.QuestionAnswered, at.Add(7*time.Minute)); !errors.Is(err, ports.ErrQuestionClosed) {
			t.Errorf("Resolve(q-first) = %v, want ErrQuestionClosed: Ask expired it", err)
		}
	})

	t.Run("Ask expires an open question whose window already passed, and returns it", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-stale", ports.QuestionKindRemindWhen), at); err != nil {
			t.Fatal(err)
		}
		expired, err := repo.Ask(ctx, rq("q-new", ports.QuestionKindRemindWhen), at.Add(3*time.Hour))
		if err != nil || expired == nil || expired.ID != "q-stale" {
			t.Fatalf("Ask = %+v, %v; want q-stale expired and returned, so the one-open rule holds in the store whatever the clock says", expired, err)
		}
	})

	t.Run("TestUndoHasItsOwnSlot: Ask never expires an undo, and an undo never expires another question", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("u-1", ports.QuestionKindUndo), at); err != nil {
			t.Fatal(err)
		}
		if expired, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRemindWhen), at.Add(time.Minute)); err != nil || expired != nil {
			t.Fatalf("Ask(remind_when) = %+v, %v; an undo is not what it replaces", expired, err)
		}
		if expired, err := repo.Ask(ctx, rq("u-2", ports.QuestionKindUndo), at.Add(2*time.Minute)); err != nil || expired != nil {
			t.Fatalf("Ask(undo) = %+v, %v; a second stop leaves two undos and expires nothing", expired, err)
		}
		if expired, err := repo.Ask(ctx, rq("q-2", ports.QuestionKindWhichReminder), at.Add(3*time.Minute)); err != nil || expired == nil || expired.ID != "q-1" {
			t.Fatalf("Ask(which_reminder) = %+v, %v; want q-1 expired and no undo touched", expired, err)
		}

		open, err := repo.OpenReminderQuestion(ctx, at.Add(4*time.Minute))
		if err != nil || open == nil || open.ID != "q-2" {
			t.Errorf("OpenReminderQuestion = %+v, %v; want q-2, never an undo", open, err)
		}
		undos, err := repo.OpenUndos(ctx, at.Add(4*time.Minute))
		if err != nil || len(undos) != 2 || undos[0].ID != "u-2" || undos[1].ID != "u-1" {
			t.Errorf("OpenUndos = %+v, %v; want u-2 then u-1, the most recent first", undos, err)
		}
	})

	t.Run("an undo carries its unit and snapshot back", func(t *testing.T) {
		repo := newRepo(t)
		u := ports.ReminderQuestion{ID: "u-1", Kind: ports.QuestionKindUndo, UnitID: "unit-7",
			Options: `{"unit_id":"unit-7","snapshot":{"triggers":[]}}`}
		if _, err := repo.Ask(ctx, u, at); err != nil {
			t.Fatal(err)
		}
		undos, err := repo.OpenUndos(ctx, at)
		if err != nil || len(undos) != 1 || undos[0].ReminderQuestion != u || !undos[0].AskedAt.Equal(at) {
			t.Errorf("OpenUndos = %+v, %v; want %+v asked at %v", undos, err, u, at)
		}
	})

	t.Run("windows: each kind reads open inside its own window and closed after it", func(t *testing.T) {
		cases := []struct {
			kind   ports.QuestionKind
			window time.Duration
		}{
			{ports.QuestionKindRemindWhen, 60 * time.Minute},
			{ports.QuestionKindWhichReminder, 60 * time.Minute},
			{ports.QuestionKindUndo, 10 * time.Minute},
		}
		for _, c := range cases {
			t.Run(string(c.kind), func(t *testing.T) {
				repo := newRepo(t)
				if _, err := repo.Ask(ctx, rq("q-1", c.kind), at); err != nil {
					t.Fatal(err)
				}
				read := func(now time.Time) int {
					if c.kind == ports.QuestionKindUndo {
						got, err := repo.OpenUndos(ctx, now)
						if err != nil {
							t.Fatal(err)
						}
						return len(got)
					}
					got, err := repo.OpenReminderQuestion(ctx, now)
					if err != nil {
						t.Fatal(err)
					}
					if got == nil {
						return 0
					}
					return 1
				}
				if read(at.Add(c.window-time.Second)) != 1 || read(at.Add(c.window)) != 1 {
					t.Errorf("%s reads closed inside its %v window; the window's last instant is still inside", c.kind, c.window)
				}
				if read(at.Add(c.window+time.Second)) != 0 {
					t.Errorf("%s reads open after its %v window", c.kind, c.window)
				}
			})
		}
	})

	t.Run("TestOpenReminderQuestionIsAPureRead: a question past its window is hidden, never closed", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRemindWhen), at); err != nil {
			t.Fatal(err)
		}
		late := at.Add(5 * time.Hour)
		for i := 0; i < 2; i++ {
			if got, err := repo.OpenReminderQuestion(ctx, late); err != nil || got != nil {
				t.Fatalf("OpenReminderQuestion past the window = %+v, %v; want nil", got, err)
			}
		}
		if latest, err := repo.LatestOpenAskedAt(ctx); err != nil || latest == nil || !latest.Equal(at) {
			t.Errorf("LatestOpenAskedAt = %v, %v; the read closed the question: it must stay open until a caller that may write expires it", latest, err)
		}
		if err := repo.Resolve(ctx, "q-1", ports.QuestionExpired, late); err != nil {
			t.Errorf("Resolve after the reads = %v; the reads must not have resolved it", err)
		}
	})

	t.Run("TestResolveIsCompareAndSet: the second resolver loses", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRemindWhen), at); err != nil {
			t.Fatal(err)
		}
		if err := repo.Resolve(ctx, "q-1", ports.QuestionAnswered, at.Add(time.Minute)); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if err := repo.Resolve(ctx, "q-1", ports.QuestionDeclined, at.Add(2*time.Minute)); !errors.Is(err, ports.ErrQuestionClosed) {
			t.Errorf("second Resolve = %v, want ErrQuestionClosed: the caller then does nothing", err)
		}
		if err := repo.Resolve(ctx, "no-such", ports.QuestionAnswered, at); !errors.Is(err, ports.ErrQuestionNotFound) {
			t.Errorf("Resolve(unknown) = %v, want ErrQuestionNotFound", err)
		}
		if got, err := repo.OpenReminderQuestion(ctx, at.Add(3*time.Minute)); err != nil || got != nil {
			t.Errorf("OpenReminderQuestion after Resolve = %+v, %v; want nil", got, err)
		}
	})

	t.Run("Resolve refuses a resolution outside the vocabulary", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("q-1", ports.QuestionKindRemindWhen), at); err != nil {
			t.Fatal(err)
		}
		if err := repo.Resolve(ctx, "q-1", ports.QuestionResolution("shrugged"), at); !errors.Is(err, ports.ErrQuestionResolutionInvalid) {
			t.Errorf("Resolve(shrugged) = %v, want ErrQuestionResolutionInvalid: the column has no CHECK, so the port is the constraint", err)
		}
		if got, err := repo.OpenReminderQuestion(ctx, at); err != nil || got == nil {
			t.Errorf("the refused Resolve closed the question: %+v, %v", got, err)
		}
	})

	t.Run("Resolve restored closes an undo", func(t *testing.T) {
		repo := newRepo(t)
		if _, err := repo.Ask(ctx, rq("u-1", ports.QuestionKindUndo), at); err != nil {
			t.Fatal(err)
		}
		if err := repo.Resolve(ctx, "u-1", ports.QuestionRestored, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if undos, err := repo.OpenUndos(ctx, at.Add(time.Minute)); err != nil || len(undos) != 0 {
			t.Errorf("OpenUndos after restored = %+v, %v; want none", undos, err)
		}
	})

	t.Run("TestRelationReadsIgnoreReminderKinds", func(t *testing.T) {
		repo := newRepo(t)
		repo.EnsureRelation(t, "rel-1", "same_topic", "unit-a", "unit-b", "a", "b")
		if err := repo.Create(ctx, ports.PendingQuestion{ID: "q-rel", Kind: ports.QuestionKindRelation, RelationID: "rel-1", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		for _, q := range []ports.ReminderQuestion{rq("q-when", ports.QuestionKindRemindWhen), rq("u-1", ports.QuestionKindUndo)} {
			if _, err := repo.Ask(ctx, q, at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}

		unasked, err := repo.Unasked(ctx)
		if err != nil || len(unasked) != 1 || unasked[0].ID != "q-rel" {
			t.Fatalf("Unasked = %+v, %v; want only the relation question: a reminder question is born asked and is not the digest's", unasked, err)
		}
		if err := repo.MarkAsked(ctx, "q-rel", at.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		open, err := repo.Open(ctx)
		if err != nil || len(open) != 1 || open[0].ID != "q-rel" {
			t.Fatalf("Open = %+v, %v; want only the relation question", open, err)
		}
		// And the other way: the reminder reads never return a relation question.
		if got, err := repo.OpenReminderQuestion(ctx, at.Add(3*time.Minute)); err != nil || got == nil || got.ID != "q-when" {
			t.Errorf("OpenReminderQuestion = %+v, %v; want q-when, not the relation question", got, err)
		}
		if undos, err := repo.OpenUndos(ctx, at.Add(3*time.Minute)); err != nil || len(undos) != 1 || undos[0].ID != "u-1" {
			t.Errorf("OpenUndos = %+v, %v; want only u-1", undos, err)
		}
	})

	t.Run("TestLatestOpenAskedAtSpansKinds", func(t *testing.T) {
		repo := newRepo(t)
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got != nil {
			t.Fatalf("LatestOpenAskedAt on an empty store = %v, %v; want nil", got, err)
		}
		repo.EnsureRelation(t, "rel-1", "same_topic", "unit-a", "unit-b", "a", "b")
		if err := repo.Create(ctx, ports.PendingQuestion{ID: "q-rel", Kind: ports.QuestionKindRelation, RelationID: "rel-1", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got != nil {
			t.Fatalf("LatestOpenAskedAt = %v, %v; a queued question has not been asked", got, err)
		}
		relAsked := at.Add(time.Hour)
		if err := repo.MarkAsked(ctx, "q-rel", relAsked); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got == nil || !got.Equal(relAsked) {
			t.Fatalf("LatestOpenAskedAt = %v, %v; want the relation question's %v", got, err, relAsked)
		}
		whenAsked := relAsked.Add(time.Hour)
		if _, err := repo.Ask(ctx, rq("q-when", ports.QuestionKindRemindWhen), whenAsked); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got == nil || !got.Equal(whenAsked) {
			t.Fatalf("LatestOpenAskedAt = %v, %v; want the reminder question's %v, newer than the relation's", got, err, whenAsked)
		}
		undoAsked := whenAsked.Add(time.Hour)
		if _, err := repo.Ask(ctx, rq("u-1", ports.QuestionKindUndo), undoAsked); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got == nil || !got.Equal(undoAsked) {
			t.Fatalf("LatestOpenAskedAt = %v, %v; want the undo's %v: every kind counts", got, err, undoAsked)
		}
		if err := repo.Resolve(ctx, "u-1", ports.QuestionRestored, undoAsked); err != nil {
			t.Fatal(err)
		}
		if err := repo.Resolve(ctx, "q-when", ports.QuestionAnswered, undoAsked); err != nil {
			t.Fatal(err)
		}
		if got, err := repo.LatestOpenAskedAt(ctx); err != nil || got == nil || !got.Equal(relAsked) {
			t.Errorf("LatestOpenAskedAt = %v, %v; a resolved question no longer counts, so the relation's %v is the newest open", got, err, relAsked)
		}
	})
}

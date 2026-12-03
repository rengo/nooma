package prospection

import (
	"testing"
	"time"
)

// TestReminderQuestionRules pins design D12's table: each reminder question
// kind has its own window, and only an undo is exempt from the three ways
// the others expire early (a message that is not the answer, one consumed by
// another answer, a newer delivery).
func TestReminderQuestionRules(t *testing.T) {
	cases := []struct {
		kind                                string
		window                              time.Duration
		otherMessage, newerDelivery, wantOK bool
	}{
		{QuestionKindRemindWhen, 60 * time.Minute, true, false, true},
		{QuestionKindWhichReminder, 60 * time.Minute, true, true, true},
		{QuestionKindUndo, 10 * time.Minute, false, false, true},
		{"relation", 0, false, false, false}, // a relation question is the digest's, not a reminder question
		{"", 0, false, false, false},
		{"nonsense", 0, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			got, ok := ReminderQuestionRules(c.kind)
			if ok != c.wantOK {
				t.Fatalf("ReminderQuestionRules(%q) ok = %v, want %v", c.kind, ok, c.wantOK)
			}
			if got.Window != c.window || got.ExpiresOnOtherMessage != c.otherMessage || got.ExpiresOnNewerDelivery != c.newerDelivery {
				t.Errorf("ReminderQuestionRules(%q) = %+v, want window %v, other message %v, newer delivery %v",
					c.kind, got, c.window, c.otherMessage, c.newerDelivery)
			}
		})
	}
}

// TestQuestionWindowConstantsAreDoc02Section13s pins the four numbers
// against the §13 rows by value; the calibration gate pins the rows' names.
func TestQuestionWindowConstantsAreDoc02Section13s(t *testing.T) {
	if AskBackWindowMinutes != 60 || WhichReminderWindowMinutes != 60 ||
		StopUndoWindowMinutes != 10 || StopReplyWindowMinutes != 120 {
		t.Fatal("a question window drifted from doc 02 §13")
	}
}

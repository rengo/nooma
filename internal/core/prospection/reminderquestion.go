package prospection

import "time"

// The kinds of a question Nooma asks about a reminder (ADR-0031, ADR-0033):
// the pending_questions.kind vocabulary (migration 0017), which ports.QuestionKind
// carries. A relation question is the digest's and has no rules here.
const (
	// QuestionKindRemindWhen asks "¿Cuándo querés que te avise?" of a
	// remind-me that named no time.
	QuestionKindRemindWhen = "remind_when"
	// QuestionKindWhichReminder asks which of several reminders a stop meant.
	QuestionKindWhichReminder = "which_reminder"
	// QuestionKindUndo holds a stop that may still be taken back.
	QuestionKindUndo = "undo"
)

// The windows of doc 02 §13 (design-repeating D12): minutes, untyped.
const (
	// AskBackWindowMinutes is how long a remind_when question waits for its time.
	AskBackWindowMinutes = 60
	// WhichReminderWindowMinutes is how long a which_reminder question waits
	// for its number.
	WhichReminderWindowMinutes = 60
	// StopUndoWindowMinutes is how long a stop can be taken back (ADR-0033).
	StopUndoWindowMinutes = 10
	// StopReplyWindowMinutes is how far back a delivery is still the reminder a
	// bare stop is about (design-repeating D22).
	StopReplyWindowMinutes = 120
)

// QuestionRules is when a reminder question stops being open of itself
// (design-repeating D12).
type QuestionRules struct {
	// Window is how long the question is open from the instant it was asked.
	Window time.Duration
	// ExpiresOnOtherMessage: a message that is not its answer, or one consumed
	// by another answer, expires it (D12 (b), (c)).
	ExpiresOnOtherMessage bool
	// ExpiresOnNewerDelivery: a delivery after it was asked expires it (D12 (d)).
	ExpiresOnNewerDelivery bool
}

// ReminderQuestionRules returns a reminder question kind's rules, false for any
// other string.
func ReminderQuestionRules(kind string) (QuestionRules, bool) {
	switch kind {
	case QuestionKindRemindWhen:
		return QuestionRules{Window: AskBackWindowMinutes * time.Minute, ExpiresOnOtherMessage: true}, true
	case QuestionKindWhichReminder:
		return QuestionRules{
			Window: WhichReminderWindowMinutes * time.Minute, ExpiresOnOtherMessage: true, ExpiresOnNewerDelivery: true,
		}, true
	case QuestionKindUndo:
		// Time only, whatever else is said or delivered meanwhile.
		return QuestionRules{Window: StopUndoWindowMinutes * time.Minute}, true
	default:
		return QuestionRules{}, false
	}
}

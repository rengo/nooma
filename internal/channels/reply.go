package channels

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rengo/nooma/internal/brain"
	"github.com/rengo/nooma/internal/core/correction"
	"github.com/rengo/nooma/internal/core/phrase"
	"github.com/rengo/nooma/internal/core/prospection"
	"github.com/rengo/nooma/internal/core/unit"
)

// RenderReply turns what a capture did into what the person is told.
//
// It renders brain.CaptureResult and nothing else: no second
// classification, no second recall, no opinion about what the outcome
// meant. The capture already decided; this says so.
//
// **It chooses which sentence, never what the sentence says.** The words
// live in internal/core/phrase, keyed by the language the classification
// read off the message (ADR-0022). That split is what lets this switch
// stay a routing table — one line per outcome — while the vocabulary
// grows a language without this file changing at all. It also moves the
// sentences somewhere they can be tested at L1, which they could not be
// while they were string literals in a channel.
//
// The switch has no default clause on purpose. A default would answer a
// new outcome with something plausible and wrong, which is exactly the
// failure test/conformance/channel_reply_totality_test.go exists to catch
// — and it can only catch it if an unhandled outcome produces an empty
// string rather than a fallback sentence.
//
// The sentences are plain and short because they are read on a phone, in a
// chat, by someone who just typed one line.
func RenderReply(result brain.CaptureResult) string {
	say := phrase.For(result.Language)

	switch result.Outcome {
	case brain.OutcomeStored:
		// Asked and not armed: the unit is kept, and the reply says why no
		// reminder was set (ADR-0031 point 7).
		if result.ArmRefused != nil {
			return fmt.Sprintf(say.NotedNotSet, refusalReason(say, result.ArmRefused))
		}
		// A dated task arms nothing: the digest of its day names it (doc 02 §7),
		// and the reply names its hour too when it was told one.
		if due := result.DueInDigest; due != nil {
			return fmt.Sprintf(say.NotedForDigest, say.Dated(phrase.Moment{At: *due, DayOnly: !result.DueInDigestTimed}, result.At))
		}
		// An event that got no reminder, its leads behind when told or only
		// night left before it, names what was read and promises no ring
		// (ADR-0047). A day alone is named by its date, not "00:00".
		if at := result.NotArmedFor; at != nil {
			return fmt.Sprintf(say.NotedOn, say.Dated(phrase.Moment{At: *at, DayOnly: atMidnight(*at)}, result.At))
		}
		return say.Noted

	case brain.OutcomeArmed:
		if result.Armed == nil {
			return ""
		}
		// **About, not FireAt.** The reply names the appointment, not the
		// nudge. A dated event's firing is a lead time before it and can
		// be clamped to the capture instant, so "Reminder set for <now>"
		// is what a correct reading of "el viernes a las 9am" looked
		// like — twice read as a misparse by the person who wrote it.
		switch result.Armed.What {
		case prospection.ArmTimer:
			// A timer fires AT its subject: one instant, said once, by its
			// hour alone on the day it was set.
			return say.TimerAt(result.Armed.FireAt, result.At)
		case prospection.ArmRecurring:
			// When it rings every time, not its next ring alone (ADR-0031 point 7).
			if result.Armed.Already {
				return everyAlready(say, result)
			}
			return say.Every(result.Armed.Rule, result.Armed.Anchor, result.Armed.About)
		default:
			about := phrase.Moment{At: result.Armed.About, DayOnly: dayOnly(result.Armed)}
			return fmt.Sprintf(say.NotedFor, say.Dated(about, result.At), askedLeads(say, result))
		}

	case brain.OutcomeArmRefused:
		if result.ArmRefused == nil {
			return ""
		}
		// **The reason travels, and now it travels typed.** A refusal a
		// person cannot act on is a refusal they will send again, so the
		// reason still reaches them — but as prospection.Refusal rather
		// than as brain's English sentence. That sentence still exists
		// and still goes to the trail, where its audience is an auditor
		// and English is correct (ADR-0022).
		return fmt.Sprintf(say.NotScheduled, refusalReason(say, result.ArmRefused))

	case brain.OutcomeConversed:
		// The model's own sentence, verbatim. This is the one reply in
		// this switch Nooma did not write, and that is the point: it comes
		// back in the language the message was written in, which is the
		// same property the table above buys for everything else.
		if result.Reply == "" {
			// A documented state, not a fallback for an unknown outcome:
			// the chat task did not answer.
			return say.NoAnswer
		}
		return result.Reply

	case brain.OutcomeOutOfScope:
		return say.OutOfScope

	case brain.OutcomeRecalled:
		// An empty recall is an answer, not an empty message; phrase says
		// both, built from what was found (ADR-0064).
		items := make([]phrase.Item, len(result.Recalled))
		for i, u := range result.Recalled {
			items[i] = recallItem(u, result.At.Location())
		}
		return say.Recall(items, result.At)

	case brain.OutcomeCorrected:
		c := result.Correction
		if c == nil {
			return say.Corrected
		}
		if c.Unchanged {
			return say.Unchanged
		}
		// A done follow-up names what it closed, or says it closed nothing
		// (ADR-0040).
		if c.Closed != "" {
			return fmt.Sprintf(say.Closed, c.Closed)
		}
		if c.NothingClosed {
			return say.NothingClosed
		}
		// What changed, named (I40): a bare "Corrected." left the user unable
		// to tell what Nooma understood, and once claimed a change of reminders
		// that never happened. Wording alone keeps the short confirmation.
		var said []string
		if c.MovedTo != nil {
			moved := phrase.Moment{At: *c.MovedTo, DayOnly: c.MovedToDayOnly}
			said = append(said, fmt.Sprintf(say.Moved, say.Dated(moved, result.At)))
		}
		switch {
		case !slices.Contains(c.Fields, correction.FieldReminderLeads):
		// An asked event's rings, leads included, are said once below.
		case c.Rings != nil && c.Rings.Event:
		case len(c.Reminders) == 0:
			said = append(said, say.NoReminderLeft)
		default:
			said = append(said, fmt.Sprintf(say.RemindYou, say.ExactLeads(c.About, c.Reminders...)))
		}
		// A remind-me that moved its item names the reminder it asked for,
		// or why none was set (ADR-0043).
		switch {
		case result.Armed != nil && result.Armed.Already:
			said = append(said, everyAlready(say, result))
		case result.Armed != nil:
			said = append(said, fmt.Sprintf(say.RemindYou, askedLeads(say, result)))
		case result.ArmRefused != nil:
			said = append(said, fmt.Sprintf(say.NotedNotSet, refusalReason(say, result.ArmRefused)))
		// An asked reminder the correction moved, or armed for the first time,
		// says when it now rings: the person asked to be reminded, and the time
		// they corrected is not the time the reminder comes.
		// An asked reminder left with no ring says so, as a capture says the one it
		// did not set, and never beside a sentence that promises a ring (client
		// ruling of 2026-12-03).
		case c.Rings != nil && c.Rings.None != prospection.RefusalNone:
			frame := say.NoRingLeft
			if c.Rings.Never {
				frame = say.NoRingYet
			}
			said = append(said, fmt.Sprintf(frame, noRingReason(say, *c.Rings)))
		case c.Rings != nil && c.Rings.None == prospection.RefusalNone && c.Rings.Event:
			said = append(said, fmt.Sprintf(say.RemindYou, leadsSaid(say, result.At, c.Rings.About, c.Rings.At, c.Rings.Later,
				c.Rings.Immediate, c.Rings.DayOnly, c.Rings.OwnLeads)))
		case c.Rings != nil && c.Rings.None == prospection.RefusalNone:
			said = append(said, say.RingsAt(c.Rings.At, result.At, c.Rings.Immediate))
		}
		if len(said) == 0 {
			return say.Corrected
		}
		return strings.Join(said, " ")

	case brain.OutcomeAsked:
		// Leads that could not be set are never answered as set (I40).
		if c := result.Correction; c != nil && c.Why == brain.AskLeadsNotSet {
			return fmt.Sprintf(say.LeadsNotSet, prospection.MaxEventLeadDays)
		}
		// The model's own question about a follow-up, in the user's words.
		if result.Reply != "" {
			return result.Reply
		}
		return say.AskWhichOne

	case brain.OutcomeTimers:
		if result.Timers == nil {
			return ""
		}
		return timersReply(say, *result.Timers, result.At)
	}
	return ""
}

// everyAlready answers a remind-me of a recurring reminder already armed: its
// rule, and when it rings next.
func everyAlready(say phrase.Set, result brain.CaptureResult) string {
	a := result.Armed
	return say.AlreadyEvery(a.Rule, a.Anchor, a.About, a.FireAt, result.At)
}

// timersReply answers a chat's list or cancel of the live timers (ADR-0051).
// A list and a which question number the timers as the prompt did, so a
// later "el 2" names the timer the user saw second.
func timersReply(say phrase.Set, a brain.TimersAnswer, now time.Time) string {
	switch {
	case a.Cancelled != nil:
		return say.TimerCancelledLine(a.Cancelled.FireAt, now, a.Cancelled.Text)
	case a.Gone:
		return say.TimerGone
	case len(a.Listed) == 0:
		return say.TimersNone
	}
	head := say.TimerWhich
	if !a.Which {
		head = say.TimersOne
		if n := len(a.Listed) + a.More; n > 1 {
			head = fmt.Sprintf(say.TimersMany, n)
		}
	}
	lines := []string{head}
	for i, t := range a.Listed {
		lines = append(lines, fmt.Sprintf("%d) %s", i+1, say.TimerLine(t.FireAt, now, t.Text)))
	}
	if a.More > 0 {
		lines = append(lines, fmt.Sprintf(say.TimersMore, a.More))
	}
	return strings.Join(lines, "\n")
}

// dayOnly reports whether an armed reminder is about a day alone: asked so,
// or an unasked one at local midnight, how a bare date is stored (ADR-0029
// point 2), whose date alone is named, not "00:00".
func dayOnly(armed *brain.Armed) bool {
	return armed.DayOnly || atMidnight(armed.About)
}

// atMidnight reports whether t, in its own zone, is a day alone: how a bare
// date is stored (ADR-0029 point 2), named by its date, not "00:00".
func atMidnight(t time.Time) bool {
	return t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0
}

// recallItem is how a recall's answer names u: its title, else its content,
// and when it is — its event, else its due day — in zone, the capture's own,
// with no hour for a day alone.
//
// A unit with an instant and no title is not said by its content (ADR-0065).
// Not the content alone: the classification writes a resolved date into it
// as YYYY-MM-DD, the one form a correction can find (doc 02 §5), which is
// what the vault needs and not what a reader in a chat does.
//
// Names is what phrase reads to tell a name from an ordinary first word: the
// title and the content, each without its own first word.
func recallItem(u unit.Unit, zone *time.Location) phrase.Item {
	var when *phrase.Moment
	at, due := u.EventAt, false
	if at == nil {
		at, due = u.DueAt, u.DueAt != nil
	}
	if at != nil {
		local := at.In(zone)
		when = &phrase.Moment{At: local, DayOnly: atMidnight(local), Due: due}
	}
	return phrase.ItemOf(u.Title, u.Content, when, u.EventAt != nil || u.DueAt != nil)
}

// askedLeads names when an armed one-shot reminder rings, every ring of it.
// An event on a day alone is also reminded the day before (ADR-0029,
// ADR-0031 point 2).
//
// Immediate is the plan's own fact, never re-derived from the two instants:
// subtracting them gives a true duration and a false promise — 41 hours reads
// as "the day before" for a reminder that arrives at once. Every reminder is
// named: a timed event has two (ADR-0029).
func askedLeads(say phrase.Set, result brain.CaptureResult) string {
	a := result.Armed
	return leadsSaid(say, result.At, a.About, a.FireAt, a.Later, a.Immediate, dayOnly(a), a.OwnLeads)
}

// leadsSaid names every ring of one event, the earliest at first and the rest
// later, as the capture reply names them (askedLeads) and a correction's does:
// a day alone by its day and hour, leads the user named as they named them
// (I44, ADR-0045), else relative to about.
func leadsSaid(say phrase.Set, told, about, first time.Time, later []time.Time, immediate, day bool, own []int) string {
	fires := append([]time.Time{first}, later...)
	if day {
		return say.DayLeads(immediate, told, about, fires...)
	}
	if own != nil && !immediate {
		return say.NamedLeads(about, own, fires...)
	}
	return say.Leads(immediate, told, about, fires...)
}

// noRingReason is why a corrected asked reminder has no ring, in the person's
// language: the capture's own words for a time already passed or too close. Every
// lead behind reads as too little time, as an asked reminder refused at capture does,
// except a day alone's, which has no clock time to be short of: its reminder hour
// has gone by, and that is said.
func noRingReason(say phrase.Set, ring brain.Ring) string {
	switch {
	case ring.None == prospection.RefusalAlreadyPast:
		return say.RefusalPast
	case ring.DayOnly:
		return say.DayRingBehind(ring.At)
	}
	return say.RefusalTooLate
}

// refusalReason renders why nothing was scheduled, in the person's
// language.
//
// An unrecognised refusal falls back to brain's own English sentence
// rather than to silence. That is a deliberate ordering of two bad
// outcomes: a reason in the wrong language is still actionable, and a
// refusal carrying no reason is one the person will simply send again.
func refusalReason(say phrase.Set, refused *brain.ArmRefused) string {
	switch refused.Why {
	case prospection.RefusalNoDate:
		return say.RefusalNoDate
	case prospection.RefusalAlreadyPast:
		return say.RefusalPast
	case prospection.RefusalTooLate:
		return say.RefusalTooLate
	default:
		return refused.Message
	}
}

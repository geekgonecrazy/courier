package calsync

import (
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"

	"github.com/geekgonecrazy/courier/store"
)

// repeatingEvent stores one VEVENT the way a sync does, so its rule, its
// exceptions and its text are all available to ExpandRecurring.
func repeatingEvent(t *testing.T, vevent string) *store.CalendarEvent {
	t.Helper()
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\n" + vevent + "END:VCALENDAR\r\n"
	calendar, err := ical.NewDecoder(strings.NewReader(ics)).Decode()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	events := calendar.Events()
	event := parseEvent(events[0], time.Unix(0, 0).UTC())
	if event == nil {
		t.Fatal("the test event has no UID or start")
	}
	event.ICal = ics
	return event
}

func day(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func TestExpandRecurringWeeklyAllDayFromLongAgo(t *testing.T) {
	// A schedule created in February 2023 that repeats every week.
	event := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:car@example.com\r\nDTSTART;VALUE=DATE:20230213\r\n"+
		"RRULE:FREQ=WEEKLY;BYDAY=MO,WE,FR\r\nSUMMARY:Car seat\r\nEND:VEVENT\r\n")

	got := ExpandRecurring(event, nil, day(2026, 12, 14), day(2026, 12, 21), 100)
	if len(got) != 3 {
		t.Fatalf("got %d occurrences, want Monday, Wednesday and Friday of one week", len(got))
	}
	want := []time.Time{day(2026, 12, 14), day(2026, 12, 16), day(2026, 12, 18)}
	for i := range want {
		if !got[i].Start.Equal(want[i]) || got[i].End == nil || !got[i].End.Equal(want[i].Add(24*time.Hour)) {
			t.Fatalf("occurrence %d = %v to %v, want %v for one day", i, got[i].Start, got[i].End, want[i])
		}
	}
	// Long before the window and long after the rule's reach there is nothing
	// to show except for the weeks the rule actually covers.
	if all := ExpandRecurring(event, nil, day(2026, 12, 14), day(2027, 1, 11), 100); len(all) != 12 {
		t.Fatalf("four weeks gave %d occurrences, want 12", len(all))
	}
}

func TestExpandRecurringKeepsLocalTimeAcrossClockChange(t *testing.T) {
	// Daily at 09:15 in Chicago, starting before the clocks change on
	// 2026-03-08 and running past it.
	event := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:morning@example.com\r\n"+
		"DTSTART;TZID=America/Chicago:20260301T091500\r\nDTEND;TZID=America/Chicago:20260301T094500\r\n"+
		"RRULE:FREQ=DAILY;COUNT=10\r\nEND:VEVENT\r\n")
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}

	got := ExpandRecurring(event, nil, day(2026, 3, 1), day(2026, 3, 12), 100)
	if len(got) != 10 {
		t.Fatalf("got %d occurrences, want 10", len(got))
	}
	for _, occurrence := range got {
		local := occurrence.Start.In(chicago)
		if local.Hour() != 9 || local.Minute() != 15 {
			t.Fatalf("occurrence at %v is %02d:%02d local, want 09:15", occurrence.Start, local.Hour(), local.Minute())
		}
		if occurrence.End == nil || occurrence.End.Sub(occurrence.Start) != 30*time.Minute {
			t.Fatalf("occurrence duration changed: %v", occurrence.End.Sub(occurrence.Start))
		}
	}
}

func TestExpandRecurringSkipsExcludedAndReplacedInstances(t *testing.T) {
	event := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:daily@example.com\r\n"+
		"DTSTART;TZID=America/Chicago:20260301T090000\r\nRRULE:FREQ=DAILY;COUNT=5\r\n"+
		"EXDATE;TZID=America/Chicago:20260303T090000\r\nEND:VEVENT\r\n")
	// The sync stored a moved instance of the same series as its own event.
	moved, err := time.ParseInLocation("20060102T150405", "20260304T140000", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	exceptions := []*store.CalendarEvent{{UID: "daily@example.com", RecurrenceID: "20260304T090000", StartAt: moved}}

	got := ExpandRecurring(event, exceptions, day(2026, 3, 1), day(2026, 3, 8), 100)
	if len(got) != 3 {
		t.Fatalf("got %d occurrences, want 5 minus one excluded and one replaced", len(got))
	}
	for _, occurrence := range got {
		local := occurrence.Start.Format("2006-01-02 15:04 MST")
		if local[8:10] == "03" || local[8:10] == "04" {
			t.Fatalf("an excluded or replaced instance was listed: %v", occurrence.Start)
		}
	}
}

func TestExpandRecurringOverlapAndLimits(t *testing.T) {
	// A two-day event every week (2026-01-04 is a Sunday): the instance that
	// starts before the window still runs into it.
	twoDay := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:trip@example.com\r\nDTSTART;VALUE=DATE:20260104\r\n"+
		"DTEND;VALUE=DATE:20260106\r\nRRULE:FREQ=WEEKLY\r\nEND:VEVENT\r\n")
	got := ExpandRecurring(twoDay, nil, day(2026, 12, 6), day(2026, 12, 7), 100)
	if len(got) != 1 || !got[0].Start.Equal(day(2026, 12, 6)) || !got[0].End.Equal(day(2026, 12, 8)) {
		t.Fatalf("two-day event starting in the window = %+v", got)
	}
	// The window begins on the second day of an instance that started earlier.
	got = ExpandRecurring(twoDay, nil, day(2026, 12, 7), day(2026, 12, 8), 100)
	if len(got) != 1 || !got[0].Start.Equal(day(2026, 12, 6)) || !got[0].End.Equal(day(2026, 12, 8)) {
		t.Fatalf("instance overlapping the window start = %+v", got)
	}
	// The limit stops the listing.
	daily := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:daily@example.com\r\nDTSTART;VALUE=DATE:20260101\r\n"+
		"RRULE:FREQ=DAILY\r\nEND:VEVENT\r\n")
	if got := ExpandRecurring(daily, nil, day(2026, 12, 1), day(2026, 12, 31), 4); len(got) != 4 {
		t.Fatalf("limit of 4 gave %d occurrences", len(got))
	}
	if got := ExpandRecurring(daily, nil, day(2026, 12, 1), day(2026, 12, 31), 0); len(got) != 0 {
		t.Fatalf("limit of 0 gave %d occurrences", len(got))
	}
}

func TestExpandRecurringEndedOrUnreadableRules(t *testing.T) {
	// A rule that ran out long before the window lists nothing.
	ended := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:old@example.com\r\nDTSTART;VALUE=DATE:20230101\r\n"+
		"RRULE:FREQ=DAILY;COUNT=3\r\nEND:VEVENT\r\n")
	if got := ExpandRecurring(ended, nil, day(2026, 12, 1), day(2026, 12, 31), 100); len(got) != 0 {
		t.Fatalf("an ended rule listed %d occurrences", len(got))
	}

	// A rule that cannot be read keeps the event visible at its stored start.
	broken := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:broken@example.com\r\nDTSTART;VALUE=DATE:20261215\r\n"+
		"RRULE:FREQ=NEVER\r\nEND:VEVENT\r\n")
	got := ExpandRecurring(broken, nil, day(2026, 12, 1), day(2026, 12, 31), 100)
	if len(got) != 1 || !got[0].Start.Equal(day(2026, 12, 15)) {
		t.Fatalf("an unreadable rule gave %+v, want the stored start once", got)
	}

	// Without stored text there is also only the stored start.
	noText := *ended
	noText.ICal = ""
	if got := ExpandRecurring(&noText, nil, day(2023, 1, 1), day(2023, 1, 2), 100); len(got) != 1 {
		t.Fatalf("an event without text gave %+v, want its stored start once", got)
	}
}

func TestExpandRecurringListOfDates(t *testing.T) {
	// A series given as a list of dates: each listed day is an instance, and
	// so is the event's own start.
	event := repeatingEvent(t, "BEGIN:VEVENT\r\nUID:dates@example.com\r\nDTSTART;VALUE=DATE:20261210\r\n"+
		"RDATE;VALUE=DATE:20261215,20261220\r\nEND:VEVENT\r\n")
	got := ExpandRecurring(event, nil, day(2026, 12, 1), day(2027, 1, 1), 100)
	if len(got) != 3 || !got[0].Start.Equal(day(2026, 12, 10)) ||
		!got[1].Start.Equal(day(2026, 12, 15)) || !got[2].Start.Equal(day(2026, 12, 20)) {
		t.Fatalf("listed dates = %+v, want the 10th, 15th and 20th", got)
	}
}

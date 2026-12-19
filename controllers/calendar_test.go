package controllers

import (
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/store"
)

func at(y int, m time.Month, d int, hour int) time.Time {
	return time.Date(y, m, d, hour, 0, 0, 0, time.UTC)
}

func end(t time.Time) *time.Time { return &t }

// TestListEventEntriesExpandsRepeatingEvents checks what a time window
// shows: a repeating event appears once per instance, an overridden instance
// takes the place of the one it replaces, and nothing is listed twice.
func TestListEventEntriesExpandsRepeatingEvents(t *testing.T) {
	master := &store.CalendarEvent{
		ID: 1, UID: "weekly", StartAt: at(2026, 12, 1, 9), EndAt: end(at(2026, 12, 1, 10)),
		RecurrenceRule: "FREQ=DAILY",
		ICal: "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\n" +
			"UID:weekly\r\nDTSTART:20261201T090000Z\r\nDTEND:20261201T100000Z\r\nRRULE:FREQ=DAILY\r\n" +
			"END:VEVENT\r\nEND:VCALENDAR\r\n",
	}
	moved := &store.CalendarEvent{ID: 3, UID: "weekly", RecurrenceID: "20261215T090000Z", StartAt: at(2026, 12, 15, 14)}
	single := &store.CalendarEvent{ID: 4, UID: "once", StartAt: at(2026, 12, 16, 9), EndAt: end(at(2026, 12, 16, 10))}
	events := []*store.CalendarEvent{master, moved, single}
	recurring := []*store.CalendarEvent{master}

	got := listEventEntries(events, recurring, at(2026, 12, 14, 0), at(2026, 12, 18, 0), 100)
	want := []struct {
		id         int64
		day, hour  int
		occurrence bool
	}{
		{1, 14, 9, true},   // instance of the series
		{3, 15, 14, false}, // the moved instance replaces the 15th at 09:00
		{1, 16, 9, true},   // same start as the single event: lower id first
		{4, 16, 9, false},
		{1, 17, 9, true},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Id != w.id || g.Occurrence != w.occurrence ||
			g.StartAt.AsTime().Day() != w.day || g.StartAt.AsTime().Hour() != w.hour {
			t.Fatalf("entry %d = id %d at %v (occurrence %v), want id %d on day %d at %d:00 (occurrence %v)",
				i, g.Id, g.StartAt.AsTime(), g.Occurrence, w.id, w.day, w.hour, w.occurrence)
		}
	}

	limited := listEventEntries(events, recurring, at(2026, 12, 14, 0), at(2026, 12, 18, 0), 3)
	if len(limited) != 3 || limited[2].Id != 1 {
		t.Fatalf("limit of 3 gave %d entries", len(limited))
	}
	// A day far from the first start still shows that day's instance, and
	// nothing else from this set of events.
	// The plain listing only ever holds events inside the window.
	none := listEventEntries(nil, recurring, at(2027, 5, 1, 0), at(2027, 5, 2, 0), 100)
	if len(none) != 1 || !none[0].Occurrence {
		t.Fatalf("a day far away gave %d entries, want one instance", len(none))
	}
}

package calsync

import (
	"errors"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"

	"github.com/geekgonecrazy/courier/store"
)

// Occurrence is one concrete instance of an event, with its own start and end.
type Occurrence struct {
	Start time.Time
	// End is nil when the event has no end of its own.
	End *time.Time
}

// ExpandRecurring lists when a repeating event happens within [from, to).
//
// exceptions are the event's overridden instances: rows with the same UID and
// a RECURRENCE-ID. They are listed as events of their own, so the occurrence
// each one replaces is left out here. limit caps the result.
//
// An event whose rule cannot be read is kept visible as a single instance at
// its stored start, so a bad rule never hides an event.
func ExpandRecurring(event *store.CalendarEvent, exceptions []*store.CalendarEvent, from, to time.Time, limit int) []Occurrence {
	if limit <= 0 {
		return nil
	}
	starts, loc, err := recurrenceStarts(event)
	if err != nil {
		loc = time.UTC
		starts = func(time.Time, time.Time) []time.Time { return []time.Time{event.StartAt} }
	}
	// An instance can begin before the window and still run into it.
	duration := time.Duration(0)
	if event.EndAt != nil && event.EndAt.After(event.StartAt) {
		duration = event.EndAt.Sub(event.StartAt)
	}
	return occurrences(starts(from.Add(-duration), to), event, exceptions, from, to, limit, loc)
}

// occurrences keeps the starts that fall in the window, in order, up to limit.
func occurrences(starts []time.Time, event *store.CalendarEvent, exceptions []*store.CalendarEvent, from, to time.Time, limit int, loc *time.Location) []Occurrence {
	var out []Occurrence
	for _, start := range starts {
		var end *time.Time
		if event.EndAt != nil {
			finish := start.Add(event.EndAt.Sub(event.StartAt))
			end = &finish
			if !finish.After(from) {
				continue
			}
		}
		if !start.Before(to) || replaced(start, event, exceptions, loc) {
			continue
		}
		out = append(out, Occurrence{Start: start, End: end})
		if len(out) == limit {
			break
		}
	}
	return out
}

// replaced reports whether an instance of the series was overridden: an event
// with the same UID whose RECURRENCE-ID names this instance's original start.
// A moved instance keeps that link even though its own start is different.
//
// The stored RECURRENCE-ID is the bare value, without its time zone, so it is
// compared with the start as written in the series' own clock, in UTC, and as
// a bare date.
func replaced(start time.Time, event *store.CalendarEvent, exceptions []*store.CalendarEvent, loc *time.Location) bool {
	keys := []string{
		start.In(loc).Format("20060102T150405"),
		start.Format("20060102T150405"),
		start.UTC().Format("20060102T150405Z"),
		start.UTC().Format("20060102T150405"),
		start.Format("20060102"),
	}
	for _, exception := range exceptions {
		if exception.UID != event.UID {
			continue
		}
		for _, key := range keys {
			if exception.RecurrenceID == key {
				return true
			}
		}
	}
	return false
}

// recurrenceStarts reads the event's own text and returns the instants of its
// rule between two times, and the clock the rule runs on. The rule is
// evaluated in the event's time zone so a repeating event keeps its local
// wall-clock time across clock changes.
func recurrenceStarts(event *store.CalendarEvent) (func(time.Time, time.Time) []time.Time, *time.Location, error) {
	ev, err := storedEvent(event)
	if err != nil {
		return nil, nil, err
	}
	dtstart := ev.Props.Get("DTSTART")
	if dtstart == nil {
		return nil, nil, errors.New("event has no start")
	}
	start, zone, _ := parseEventTime(dtstart)
	wall := start.In(location(zone))
	set := rrule.Set{}
	set.DTStart(time.Date(
		wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), 0, wall.Location(),
	))
	repeats, hasRule := false, false
	if rule := textProp(&ev.Props, "RRULE"); rule != "" {
		parsed, err := rrule.StrToRRule(rule)
		if err != nil {
			return nil, nil, err
		}
		set.RRule(parsed)
		repeats, hasRule = true, true
	}
	dated := false
	for _, prop := range ev.Props["RDATE"] {
		for _, value := range strings.Split(prop.Value, ",") {
			if at := recurrenceTime(value, prop); !at.IsZero() {
				set.RDate(at)
				repeats, dated = true, true
			}
		}
	}
	if dated && !hasRule {
		// A series made only of listed dates still begins at its start.
		set.RDate(set.GetDTStart())
	}
	for _, prop := range ev.Props["EXDATE"] {
		for _, value := range strings.Split(prop.Value, ",") {
			if at := recurrenceTime(value, prop); !at.IsZero() {
				set.ExDate(at)
			}
		}
	}
	if !repeats {
		return nil, nil, errors.New("event does not repeat")
	}
	return func(after, before time.Time) []time.Time { return set.Between(after, before, true) }, wall.Location(), nil
}

// storedEvent finds the event's VEVENT in the calendar text stored with it.
// One resource can hold several events, so the UID and RECURRENCE-ID pick
// the right one.
func storedEvent(event *store.CalendarEvent) (*ical.Event, error) {
	if event.ICal == "" {
		return nil, errors.New("event text is not stored")
	}
	calendar, err := ical.NewDecoder(strings.NewReader(event.ICal)).Decode()
	if err != nil {
		return nil, err
	}
	events := calendar.Events()
	for i := range events {
		ev := &events[i]
		if textProp(&ev.Props, "UID") == event.UID && rawProp(&ev.Props, "RECURRENCE-ID") == event.RecurrenceID {
			return ev, nil
		}
	}
	return nil, errors.New("event is missing from its stored text")
}

// recurrenceTime reads one date or date-time of an RDATE or EXDATE list.
// The zero time is returned for a value that cannot be read.
func recurrenceTime(value string, prop ical.Prop) time.Time {
	value = strings.TrimSpace(value)
	if len(value) == 8 {
		if at, err := time.Parse("20060102", value); err == nil {
			return at
		}
		return time.Time{}
	}
	if zone := prop.Params.Get("TZID"); zone != "" {
		if at, err := time.ParseInLocation("20060102T150405", value, location(zone)); err == nil {
			return at
		}
		return time.Time{}
	}
	for _, layout := range []string{"20060102T150405Z", "20060102T150405"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at
		}
	}
	return time.Time{}
}

func location(zone string) *time.Location {
	if zone == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(zone); err == nil {
		return loc
	}
	// A zone the time zone database does not know: the sync kept the
	// wall-clock time as written, so the rule runs on that same clock.
	return time.UTC
}

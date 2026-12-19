package calsync

import (
	"bytes"
	"time"

	"github.com/emersion/go-ical"

	"github.com/geekgonecrazy/courier/store"
)

// objectEvents turns every VEVENT of a calendar object into a store row.
// An event the library can't make sense of is skipped rather than failing
// the sync: one malformed resource must not stop a calendar.
func objectEvents(obj Object, accountID, calendarID int64, now time.Time) ([]*store.CalendarEvent, error) {
	if obj.Data == nil {
		return nil, nil
	}
	// The raw text is a convenience; an object the encoder rejects (a
	// VCALENDAR missing PRODID or VERSION, say) still syncs without it.
	raw, _ := encodeICal(obj.Data)
	var out []*store.CalendarEvent
	for _, ev := range obj.Data.Events() {
		e := parseEvent(ev, now)
		if e == nil {
			continue
		}
		e.AccountID = accountID
		e.CalendarID = calendarID
		e.Path = obj.Path
		e.ETag = obj.ETag
		e.ICal = raw
		out = append(out, e)
	}
	return out, nil
}

// parseEvent converts one VEVENT, or returns nil when it lacks a UID or a
// DTSTART (nothing to identify or place in time).
func parseEvent(ev ical.Event, now time.Time) *store.CalendarEvent {
	uid := textProp(&ev.Props, "UID")
	dtstart := ev.Props.Get("DTSTART")
	if uid == "" || dtstart == nil {
		return nil
	}
	start, startTZ, allDay := parseEventTime(dtstart)
	e := &store.CalendarEvent{
		UID:            uid,
		RecurrenceID:   rawProp(&ev.Props, "RECURRENCE-ID"),
		Summary:        textProp(&ev.Props, "SUMMARY"),
		Location:       textProp(&ev.Props, "LOCATION"),
		Description:    textProp(&ev.Props, "DESCRIPTION"),
		RecurrenceRule: textProp(&ev.Props, "RRULE"),
		StartAt:        start,
		StartTZ:        startTZ,
		AllDay:         allDay,
		UpdatedAt:      now,
	}
	switch dtend := ev.Props.Get("DTEND"); {
	case dtend != nil:
		end, endTZ, _ := parseEventTime(dtend)
		e.EndAt, e.EndTZ = &end, endTZ
	case ev.Props.Get("DURATION") != nil:
		if dur, err := ev.Props.Get("DURATION").Duration(); err == nil {
			end := start.Add(dur)
			e.EndAt, e.EndTZ = &end, startTZ
		}
	case allDay:
		// A date-only DTSTART with no end lasts one day.
		end := start.Add(24 * time.Hour)
		e.EndAt = &end
	}
	return e
}

// parseEventTime reads a DTSTART/DTEND value.
//
// All-day values (VALUE=DATE) become midnight UTC of that date with an
// empty time zone. Date-times with a TZID are converted to the instant they
// denote and keep the zone name. Floating times (no TZID, no trailing Z) are
// read as if UTC and keep an empty zone, so callers can show the wall-clock
// time as written.
func parseEventTime(p *ical.Prop) (time.Time, string, bool) {
	tzid := p.Params.Get("TZID")
	if p.ValueType() == ical.ValueDate || len(p.Value) == 8 {
		if t, err := time.ParseInLocation("20060102", p.Value, time.UTC); err == nil {
			return t, "", true
		}
		return time.Time{}, "", true
	}
	if tzid == "" {
		if t, err := p.DateTime(time.UTC); err == nil {
			return t.UTC(), "", false
		}
		return time.Time{}, "", false
	}
	if t, err := p.DateTime(time.UTC); err == nil {
		// go-ical resolved the TZID: a real instant.
		return t.UTC(), tzid, false
	}
	// A TZID the time zone database doesn't know (vendor-specific or
	// Windows zone names): keep the wall-clock time as written.
	if t, err := time.ParseInLocation("20060102T150405", p.Value, time.UTC); err == nil {
		return t, tzid, false
	}
	return time.Time{}, tzid, false
}

func encodeICal(cal *ical.Calendar) (string, error) {
	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// textProp reads a text property, unescaped; falls back to the raw value
// when the property isn't typed as text.
func textProp(props *ical.Props, name string) string {
	p := props.Get(name)
	if p == nil {
		return ""
	}
	if s, err := p.Text(); err == nil {
		return s
	}
	return p.Value
}

func rawProp(props *ical.Props, name string) string {
	if p := props.Get(name); p != nil {
		return p.Value
	}
	return ""
}

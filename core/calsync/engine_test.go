package calsync

// Tests for the CalDAV sync engine against the scripted server from
// internal/caldavtest. All data is synthetic.

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"

	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/internal/caldavtest"
	"github.com/geekgonecrazy/courier/store"
	"github.com/geekgonecrazy/courier/store/sqlite"
)

const (
	davUser = caldavtest.Username
	davPass = caldavtest.Password
)

// --- sample data ---

func eventICS(uid, summary string, start string, extra ...string) string {
	lines := []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Example//Test//EN", "BEGIN:VEVENT",
		"UID:" + uid, "DTSTAMP:20261218T080000Z", "DTSTART:" + start, "SUMMARY:" + summary}
	lines = append(lines, extra...)
	lines = append(lines, "END:VEVENT", "END:VCALENDAR")
	return strings.Join(lines, "\r\n") + "\r\n"
}

const (
	standupICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:standup\r\nDTSTAMP:20261218T080000Z\r\n" +
		"DTSTART;TZID=America/New_York:20261221T093000\r\nDTEND;TZID=America/New_York:20261221T100000\r\n" +
		"RRULE:FREQ=WEEKLY;BYDAY=MO,WE,FR\r\nSUMMARY:Team standup\r\nLOCATION:Room 4\r\n" +
		"DESCRIPTION:Daily sync\\nSecond line\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	tripICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:trip\r\nDTSTAMP:20261218T080000Z\r\n" +
		"DTSTART;VALUE=DATE:20261224\r\nDTEND;VALUE=DATE:20261227\r\nSUMMARY:Holiday trip\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	lunchICS = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:lunch\r\nDTSTAMP:20261218T080000Z\r\n" +
		"DTSTART:20261222T120000Z\r\nDURATION:PT45M\r\nSUMMARY:Lunch with Sam\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
)

// --- harness ---

type harness struct {
	fs   *caldavtest.Server
	st   *sqlite.Store
	eng  *Engine
	user int64
	acct int64
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fs, url := caldavtest.Start(t)
	st, err := sqlite.Open(t.TempDir() + "/cal.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(st, box, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	u, err := st.Users().Create(ctx, "user@example.com", "hash", "")
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := box.Encrypt([]byte(davPass))
	id, err := st.CalendarAccounts().Create(ctx, &store.CalendarAccount{
		UserID: u.ID, Label: "iCloud", URL: url, Username: davUser, PasswordEnc: enc, Enabled: true, CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &harness{fs: fs, st: st, eng: eng, user: u.ID, acct: id}
}

func (h *harness) sync(t *testing.T) *SyncResult {
	t.Helper()
	res, err := h.eng.Sync(context.Background(), h.acct)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return res
}

func (h *harness) account(t *testing.T) *store.CalendarAccount {
	t.Helper()
	a, err := h.st.CalendarAccounts().Get(context.Background(), h.user, h.acct)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (h *harness) calendars(t *testing.T) []*store.Calendar {
	t.Helper()
	cals, err := h.st.Calendars().List(context.Background(), h.user, h.acct)
	if err != nil {
		t.Fatal(err)
	}
	return cals
}

func (h *harness) events(t *testing.T, calID int64) []*store.CalendarEvent {
	t.Helper()
	evs, err := h.st.CalendarEvents().List(context.Background(), h.user, calID,
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC), 100)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func (h *harness) calByName(t *testing.T, name string) *store.Calendar {
	t.Helper()
	for _, c := range h.calendars(t) {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("calendar %q not found", name)
	return nil
}

func (h *harness) syncCalls() int {
	a, _ := h.fs.Counts()
	return a
}

func (h *harness) queryCalls() int {
	_, b := h.fs.Counts()
	return b
}

func TestSyncFullReportWhenSyncCollectionUnsupported(t *testing.T) {
	h := newHarness(t)
	h.fs.AddCalendar("/me/calendars/work/", "Work", "#03a9f4", "VEVENT")
	h.fs.AddCalendar("/me/calendars/home/", "Home", "")
	h.fs.AddCalendar("/me/calendars/tasks/", "Tasks", "", "VTODO")
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/standup.ics", standupICS)
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/trip.ics", tripICS)
	h.fs.AddObject("/me/calendars/home/", "/me/calendars/home/lunch.ics", lunchICS)

	res := h.sync(t)
	if res.Calendars != 2 || res.Events != 3 {
		t.Fatalf("first sync = %+v, want 2 calendars (task list skipped) and 3 events", res)
	}
	cals := h.calendars(t)
	if len(cals) != 2 {
		t.Fatalf("calendars = %+v", cals)
	}
	work := h.calByName(t, "Work")
	if work.Path != "/me/calendars/work/" || work.Color != "#03a9f4" || work.SyncToken != "" || work.LastSyncAt == nil {
		t.Fatalf("work calendar = %+v", work)
	}
	// One sync-collection attempt per calendar, both rejected.
	if h.syncCalls() != 2 {
		t.Fatalf("sync-collection tried %d times, want 2", h.syncCalls())
	}
	acct := h.account(t)
	if acct.LastError != "" || acct.LastSyncAt == nil || acct.Syncing {
		t.Fatalf("account after sync = %+v", acct)
	}

	// Parsed events.
	var standup, trip *store.CalendarEvent
	for _, ev := range h.events(t, work.ID) {
		switch ev.UID {
		case "standup":
			standup = ev
		case "trip":
			trip = ev
		}
	}
	if standup == nil || trip == nil {
		t.Fatalf("events = %+v", h.events(t, work.ID))
	}
	ny, _ := time.LoadLocation("America/New_York")
	wantStart := time.Date(2026, 12, 21, 9, 30, 0, 0, ny)
	if !standup.StartAt.Equal(wantStart) || standup.StartTZ != "America/New_York" || standup.EndTZ != "America/New_York" {
		t.Errorf("standup start = %v (%s), end tz %q", standup.StartAt, standup.StartTZ, standup.EndTZ)
	}
	if standup.Summary != "Team standup" || standup.Location != "Room 4" || standup.Description != "Daily sync\nSecond line" ||
		standup.RecurrenceRule != "FREQ=WEEKLY;BYDAY=MO,WE,FR" {
		t.Errorf("standup fields = %+v", standup)
	}
	if !strings.Contains(standup.ICal, "BEGIN:VEVENT") || standup.Path != "/me/calendars/work/standup.ics" {
		t.Errorf("standup raw/path = %q %q", standup.ICal, standup.Path)
	}
	// All-day: midnight UTC, no zone, three days long.
	if !trip.AllDay || trip.StartAt != time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC) || trip.StartTZ != "" ||
		trip.EndAt == nil || !trip.EndAt.Equal(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("trip = %+v", trip)
	}
	lunch := h.events(t, h.calByName(t, "Home").ID)
	if len(lunch) != 1 || lunch[0].EndAt == nil || lunch[0].EndAt.Sub(lunch[0].StartAt) != 45*time.Minute || lunch[0].StartTZ != "" {
		t.Errorf("lunch (DURATION, UTC time) = %+v", lunch)
	}

	// The server changes: a new event, a deleted one. Still a full report.
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/retro.ics", eventICS("retro", "Retro", "20261222T150000Z"))
	h.fs.RemoveObject("/me/calendars/work/", "/me/calendars/work/trip.ics")
	// A full report re-stores every current event (standup, retro, lunch).
	res = h.sync(t)
	if res.Events != 3 || res.Calendars != 2 || h.syncCalls() != 4 {
		t.Fatalf("second sync = %+v", res)
	}
	var haveRetro, haveTrip bool
	for _, ev := range h.events(t, work.ID) {
		haveRetro = haveRetro || ev.UID == "retro"
		haveTrip = haveTrip || ev.UID == "trip"
	}
	if !haveRetro || haveTrip {
		t.Fatalf("after server changes: retro=%v trip=%v", haveRetro, haveTrip)
	}
}

func TestSyncCollectionIncremental(t *testing.T) {
	h := newHarness(t)
	h.fs.AddCalendar("/me/calendars/work/", "Work", "")
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/a.ics", eventICS("a", "First", "20261221T100000Z"))
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/b.ics", eventICS("b", "Second", "20261222T100000Z"))

	// Initial sync-collection: empty token → everything, plus a token.
	h.fs.SetSync("token-1", []string{"/me/calendars/work/a.ics", "/me/calendars/work/b.ics"}, nil, false)
	res := h.sync(t)
	work := h.calByName(t, "Work")
	if res.Events != 2 || len(h.events(t, work.ID)) != 2 || work.SyncToken != "token-1" || h.queryCalls() != 0 {
		t.Fatalf("initial sync-collection: %+v token=%q queryCalls=%d", res, work.SyncToken, h.queryCalls())
	}

	// Incremental: one changed (listed without data, so it is fetched), one deleted.
	// A comma in a text value is escaped in iCalendar (go-ical's Text splits on bare commas).
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/a.ics", eventICS("a", "First\\, moved", "20261223T100000Z"))
	h.fs.SetSync("token-2", []string{"/me/calendars/work/a.ics"}, []string{"/me/calendars/work/b.ics"}, true)
	res = h.sync(t)
	work = h.calByName(t, "Work")
	if res.Events != 1 || res.Removed != 1 || work.SyncToken != "token-2" {
		t.Fatalf("incremental sync = %+v token=%q", res, work.SyncToken)
	}
	evs := h.events(t, work.ID)
	if len(evs) != 1 || evs[0].UID != "a" || evs[0].Summary != "First, moved" ||
		!evs[0].StartAt.Equal(time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("events after incremental sync = %+v", evs)
	}
	// Upsert replaced the row rather than adding one.
	if got, err := h.st.CalendarEvents().Get(context.Background(), h.user, evs[0].ID); err != nil || got.UID != "a" {
		t.Fatalf("get = %+v (%v)", got, err)
	}

	// The token expires (server rejects it): fall back to a full report,
	// which sees everything the server still has (a, b and the new c).
	h.fs.RejectSync()
	h.fs.AddObject("/me/calendars/work/", "/me/calendars/work/c.ics", eventICS("c", "Third", "20261224T100000Z"))
	res = h.sync(t)
	work = h.calByName(t, "Work")
	if res.Events != 3 || len(h.events(t, work.ID)) != 3 || h.queryCalls() != 1 {
		t.Fatalf("fallback = %+v queryCalls=%d", res, h.queryCalls())
	}
	if work.SyncToken != "token-2" {
		t.Fatalf("token lost on fallback: %q", work.SyncToken)
	}
}

func TestSyncFailureIsRecorded(t *testing.T) {
	h := newHarness(t)
	h.fs.FailAuth()
	if _, err := h.eng.Sync(context.Background(), h.acct); err == nil {
		t.Fatal("bad credentials should fail")
	}
	acct := h.account(t)
	if acct.LastError == "" || acct.LastSyncAt == nil || acct.Syncing {
		t.Fatalf("failure not recorded: %+v", acct)
	}
	if strings.Contains(acct.LastError, davPass) {
		t.Fatalf("error leaks the password: %q", acct.LastError)
	}
	if _, err := h.eng.Sync(context.Background(), 9999); err == nil {
		t.Fatal("unknown account should fail")
	}
}

func TestParseEventTimes(t *testing.T) {
	cases := []struct {
		name    string
		dtstart string
		want    time.Time
		tz      string
		allDay  bool
	}{
		{"utc", "20261221T093000Z", time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC), "", false},
		{"floating", "20261221T093000", time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC), "", false},
		{"date", "20261221", time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), "", true},
	}
	for _, c := range cases {
		p := ical.NewProp("DTSTART")
		p.SetValueType(ical.ValueDateTime)
		if c.allDay {
			p.SetValueType(ical.ValueDate)
		}
		p.Value = c.dtstart
		got, tz, allDay := parseEventTime(p)
		if !got.Equal(c.want) || tz != c.tz || allDay != c.allDay {
			t.Errorf("%s: = %v %q %v", c.name, got, tz, allDay)
		}
	}
	// A TZID Go doesn't know keeps the wall-clock time and the zone name.
	p := ical.NewProp("DTSTART")
	p.Value = "20261221T093000"
	p.Params.Add("TZID", "/internetsoftware.org/Europe/Paris oh no such zone")
	got, tz, allDay := parseEventTime(p)
	if tz == "" || allDay || got.Hour() != 9 {
		t.Errorf("unknown tzid: %v %q %v", got, tz, allDay)
	}
	// An exception instance is a separate row from its master.
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:weekly\r\nDTSTART:20261221T090000Z\r\n" +
		"RRULE:FREQ=WEEKLY\r\nSUMMARY:Weekly\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:weekly\r\n" +
		"RECURRENCE-ID:20261228T090000Z\r\nDTSTART:20261229T090000Z\r\nSUMMARY:Weekly (moved)\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	cal, err := ical.NewDecoder(strings.NewReader(ics)).Decode()
	if err != nil {
		t.Fatal(err)
	}
	evs, err := objectEvents(Object{Path: "/x.ics", Data: cal}, 1, 2, time.Now())
	if err != nil || len(evs) != 2 || evs[0].RecurrenceID != "" || evs[1].RecurrenceID != "20261228T090000Z" {
		t.Fatalf("recurring + exception = %+v (%v)", evs, err)
	}
	// Junk is skipped, not fatal.
	cal, _ = ical.NewDecoder(strings.NewReader("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nSUMMARY:no uid\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")).Decode()
	if evs, _ := objectEvents(Object{Path: "/y.ics", Data: cal}, 1, 2, time.Now()); len(evs) != 0 {
		t.Fatalf("event without UID/DTSTART stored: %+v", evs)
	}
}

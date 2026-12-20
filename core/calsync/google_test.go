package calsync

// Tests for Google calendar accounts: the CalDAV client authenticates every
// request with a bearer access token instead of basic auth. The scripted
// server from core/caldavtest stands in for Google's CalDAV endpoint.
// Tokens and addresses are synthetic.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/core/caldavtest"
	"github.com/geekgonecrazy/courier/store"
	"github.com/geekgonecrazy/courier/store/sqlite"
)

const googleEmail = "person@example.com"

// fakeTokens stands in for the Google token source.
type fakeTokens struct {
	token string
	err   error
	seen  []string // the encrypted refresh tokens it was asked about
}

func (f *fakeTokens) AccessToken(_ context.Context, tokenEnc string) (string, error) {
	f.seen = append(f.seen, tokenEnc)
	return f.token, f.err
}

// googleHarness is a store and engine with one Google calendar account
// pointing at the scripted server, which holds two calendars and an event.
type googleHarness struct {
	fs   *caldavtest.Server
	st   *sqlite.Store
	eng  *Engine
	acct *store.CalendarAccount
	user int64
}

func newGoogleHarness(t *testing.T, tokens *fakeTokens) *googleHarness {
	t.Helper()
	fs, davURL := caldavtest.Start(t)
	fs.AddCalendar("/me/calendars/personal/", "Personal", "#03a9f4", "VEVENT")
	fs.AddCalendar("/me/calendars/work/", "Work", "", "VEVENT")
	fs.AddObject("/me/calendars/personal/", "/me/calendars/personal/standup.ics", standupICS)
	fs.AddObject("/me/calendars/work/", "/me/calendars/work/trip.ics", tripICS)

	st, err := sqlite.Open(t.TempDir() + "/cal.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	box, err := secret.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, err := st.Users().Create(ctx, "user@example.com", "hash", "")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := box.Encrypt([]byte("refresh-token-1"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.CalendarAccounts().Create(ctx, &store.CalendarAccount{
		UserID: u.ID, Label: googleEmail, URL: davURL, Username: googleEmail, PasswordEnc: enc,
		Enabled: true, CreatedAt: time.Now(),
		AuthType: store.AuthTypeGoogle, Email: googleEmail, GoogleLink: store.GoogleLink(u.ID, googleEmail),
	})
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(st, box, nil)
	eng.Tokens = tokens
	acct, err := st.CalendarAccounts().GetForSync(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return &googleHarness{fs: fs, st: st, eng: eng, acct: acct, user: u.ID}
}

func (h *googleHarness) account(t *testing.T) *store.CalendarAccount {
	t.Helper()
	a, err := h.st.CalendarAccounts().GetForSync(context.Background(), h.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (h *googleHarness) events(t *testing.T) []*store.CalendarEvent {
	t.Helper()
	cals, err := h.st.Calendars().List(context.Background(), h.user, h.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	var events []*store.CalendarEvent
	for _, c := range cals {
		evs, err := h.st.CalendarEvents().List(context.Background(), h.user, c.ID,
			time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2035, 1, 1, 0, 0, 0, 0, time.UTC), 100)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, evs...)
	}
	return events
}

func TestSyncGoogleAccountWithBearerToken(t *testing.T) {
	tokens := &fakeTokens{token: "access-token-1"}
	h := newGoogleHarness(t, tokens)
	h.fs.EnableBearer("access-token-1")

	res, err := h.eng.Sync(context.Background(), h.acct.ID)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Calendars != 2 || res.Events != 2 || len(h.events(t)) != 2 {
		t.Fatalf("sync = %+v with %d events, want 2 calendars and 2 events", res, len(h.events(t)))
	}
	if a := h.account(t); a.LastError != "" {
		t.Fatalf("last_error = %q", a.LastError)
	}

	// Every request carried the bearer token from the token source; none
	// used basic auth, also not in addition to the token.
	stats := h.fs.AuthStats()
	if stats.Bearer == 0 || stats.Basic != 0 || stats.Unauthorized != 0 {
		t.Fatalf("authorization headers seen = %+v, want only accepted bearer tokens", stats)
	}
	if len(tokens.seen) == 0 || tokens.seen[0] != h.acct.PasswordEnc || tokens.seen[0] == "refresh-token-1" {
		t.Fatalf("the token source was asked about %v, want the account's encrypted refresh token", tokens.seen)
	}

	// A password account is unaffected: it still authenticates with basic
	// auth and never with a token.
	passwordHarness := newHarness(t)
	passwordHarness.fs.EnableBearer("") // bearer mode off: basic auth as usual
	passwordHarness.sync(t)
	if stats := passwordHarness.fs.AuthStats(); stats.Bearer != 0 {
		t.Fatalf("a password account sent bearer tokens: %+v", stats)
	}
}

func TestSyncGoogleAccountWhenAccessWasRevoked(t *testing.T) {
	h := newGoogleHarness(t, &fakeTokens{err: google.ErrRevoked})
	_, err := h.eng.Sync(context.Background(), h.acct.ID)
	if err == nil || !strings.Contains(err.Error(), google.ErrRevoked.Error()) {
		t.Fatalf("sync with a revoked token = %v", err)
	}
	// The account says what to do, in so many words.
	if a := h.account(t); a.LastError != "Google access was revoked; sign in again" || a.Syncing {
		t.Fatalf("account after the failed sync = %+v", a)
	}
	// Nothing was sent to the calendar server with a stale or missing token.
	if stats := h.fs.AuthStats(); stats != (caldavtest.AuthStats{}) {
		t.Fatalf("requests reached the calendar server: %+v", stats)
	}

	// Any other failure to get a token (Google unreachable, a misconfigured
	// client) is reported the same way: the reason alone.
	h.eng.Tokens = &fakeTokens{err: errors.New("token endpoint answered \"invalid_client\"")}
	_, err = h.eng.Sync(context.Background(), h.acct.ID)
	if a := h.account(t); a.LastError != `token endpoint answered "invalid_client"` {
		t.Fatalf("last_error = %q, want the token error without the request path (err: %v)", a.LastError, err)
	}
}

func TestGoogleAccountDiscoveryFallbacks(t *testing.T) {
	// Google's endpoint need not answer principal discovery at its root;
	// the calendar collection it documents for the account is tried then.
	h := newGoogleHarness(t, &fakeTokens{token: "access-token-1"})
	h.fs.EnableBearer("access-token-1")
	h.fs.NoPrincipal(googleEmail)
	if got := google.CalDAVEventsPath(" " + googleEmail); got != "/"+googleEmail+"/events" {
		t.Fatalf("CalDAVEventsPath = %q", got)
	}
	res, err := h.eng.Sync(context.Background(), h.acct.ID)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Calendars != 2 || len(h.events(t)) != 2 {
		t.Fatalf("sync through the documented collection = %+v with %d events", res, len(h.events(t)))
	}

	// Without a token source (a server built without Google support) a
	// Google account cannot connect, and says so.
	h.eng.Tokens = nil
	if _, err := h.eng.Sync(context.Background(), h.acct.ID); err == nil || !strings.Contains(err.Error(), "Google account") {
		t.Fatalf("sync without a token source = %v", err)
	}
}

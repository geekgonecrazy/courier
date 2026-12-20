// Package caldavtest provides a scripted CalDAV server for tests. PROPFIND
// and calendar-query REPORTs are answered by go-webdav's own CalDAV handler
// over an in-memory backend; sync-collection (RFC 6578) answers are scripted
// by hand, since that handler doesn't implement them. Every request must
// carry the test user's basic-auth credentials.
package caldavtest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav/caldav"
)

// Credentials the server accepts.
const (
	Username = "me@example.com"
	Password = "app-specific-password"
)

// Server is a scripted CalDAV server. Call SetSync to decide what the next
// sync-collection request returns; by default the server rejects them, as
// a server without RFC 6578 support would.
type Server struct {
	handler http.Handler
	be      *memBackend

	mu              sync.Mutex
	syncOK          bool
	syncToken       string
	syncUpdates     []string // object paths returned as updated
	syncDeletes     []string // object paths returned as deleted
	syncOmitData    bool     // list updates without calendar-data
	syncCalls       int
	queryCalls      int
	authFail        bool
	bearerToken     string // the bearer token accepted; "" = bearer auth off
	stats           AuthStats
	noPrincipal     bool   // principal discovery fails, as on Google's endpoint
	noPrincipalUser string // the account whose documented collection answers instead
}

// AuthStats counts how the server has been authenticated so far.
type AuthStats struct {
	// Bearer is the number of requests that carried the accepted bearer
	// token; Basic of requests that tried basic auth; Unauthorized of
	// requests that carried neither, a wrong bearer token, or arrived
	// while auth was scripted to fail.
	Bearer       int
	Basic        int
	Unauthorized int
}

// Start boots the server and returns it with its base URL.
func Start(t TB) (*Server, string) {
	t.Helper()
	be := newMemBackend()
	s := &Server{be: be, handler: &caldav.Handler{Backend: be, Prefix: "/"}}
	be.noPrincipalFn = func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.noPrincipal
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, srv.URL
}

// TB is the subset of testing.TB the server needs.
type TB interface {
	Helper()
	Cleanup(func())
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	authFail := s.authFail
	bearer := s.bearerToken
	auth := r.Header.Get("Authorization")
	switch {
	case authFail:
		s.stats.Unauthorized++
		s.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="caldav"`)
		http.Error(w, "401 unauthorized", http.StatusUnauthorized)
		return
	case bearer != "":
		if auth == "Bearer "+bearer {
			s.stats.Bearer++
			s.mu.Unlock()
			break // authenticated; serve below
		}
		if strings.HasPrefix(auth, "Basic ") {
			s.stats.Basic++
		} else {
			s.stats.Unauthorized++
		}
		s.mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Bearer realm="caldav"`)
		http.Error(w, "401 unauthorized", http.StatusUnauthorized)
		return
	default:
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(Username+":"+Password))
		if auth != want {
			s.stats.Unauthorized++
			s.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="caldav"`)
			http.Error(w, "401 unauthorized", http.StatusUnauthorized)
			return
		}
		s.mu.Unlock()
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method == "REPORT" && bytes.Contains(body, []byte("sync-collection")) {
		s.mu.Lock()
		s.syncCalls++
		token, updates, deletes, omit := s.syncToken, s.syncUpdates, s.syncDeletes, s.syncOmitData
		ok := s.syncOK
		s.mu.Unlock()
		if !ok {
			http.Error(w, "403 sync-collection is not supported", http.StatusForbidden)
			return
		}
		s.writeSyncResponse(w, token, updates, deletes, omit)
		return
	}
	if r.Method == "REPORT" {
		s.mu.Lock()
		s.queryCalls++
		s.mu.Unlock()
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mu.Lock()
	noPrincipal, principalUser := s.noPrincipal, s.noPrincipalUser
	s.mu.Unlock()
	if noPrincipal && r.Method == "PROPFIND" && r.URL.Path == "/"+principalUser+"/events" {
		// The documented calendar collection answers in place of the
		// principal (RFC 4791 §6.4.1 shape, scripted by hand).
		s.writeFallbackCalendars(w, r)
		return
	}
	s.handler.ServeHTTP(w, r)
}

// writeFallbackCalendars answers a PROPFIND on the account's documented
// collection with its calendars, so a client that fell back to the
// collection (no principal) still finds them.
func (s *Server) writeFallbackCalendars(w http.ResponseWriter, _ *http.Request) {
	s.be.mu.Lock()
	paths := make([]string, 0, len(s.be.cals))
	for p := range s.be.cals {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	cals := make([]caldav.Calendar, len(paths))
	for i, p := range paths {
		cals[i] = s.be.cals[p]
	}
	s.be.mu.Unlock()

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">`)
	for _, c := range cals {
		b.WriteString(`<D:response><D:href>` + xmlEscape(c.Path) + `</D:href><D:propstat><D:prop>`)
		b.WriteString(`<D:resourcetype><D:collection/><C:calendar/></D:resourcetype>`)
		b.WriteString(`<D:displayname>` + xmlEscape(c.Name) + `</D:displayname>`)
		if c.Color != "" {
			b.WriteString(`<C:calendar-color>` + xmlEscape(c.Color) + `</C:calendar-color>`)
		}
		b.WriteString(`</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`)
	}
	b.WriteString(`</D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write([]byte(b.String()))
}

// AddCalendar registers an event calendar (path, display name, color).
func (s *Server) AddCalendar(path, name, color string, components ...string) {
	s.be.mu.Lock()
	defer s.be.mu.Unlock()
	s.be.cals[path] = caldav.Calendar{Path: path, Name: name, Color: color, SupportedComponentSet: components}
}

// AddObject stores (or replaces) a VEVENT resource under a calendar.
func (s *Server) AddObject(calPath, objPath, ics string) {
	s.be.mu.Lock()
	defer s.be.mu.Unlock()
	cal, err := ical.NewDecoder(strings.NewReader(ics)).Decode()
	if err != nil {
		panic("caldavtest: bad test data: " + err.Error())
	}
	var kept []caldav.CalendarObject
	for _, o := range s.be.objs[calPath] {
		if o.Path != objPath {
			kept = append(kept, o)
		}
	}
	s.be.objs[calPath] = append(kept, caldav.CalendarObject{Path: objPath, Data: cal, ETag: "\"etag-" + objPath + "\""})
}

// RemoveObject deletes a resource, as a client deleting an event would.
func (s *Server) RemoveObject(calPath, objPath string) {
	s.be.mu.Lock()
	defer s.be.mu.Unlock()
	var kept []caldav.CalendarObject
	for _, o := range s.be.objs[calPath] {
		if o.Path != objPath {
			kept = append(kept, o)
		}
	}
	s.be.objs[calPath] = kept
}

// SetSync scripts the next sync-collection answers and marks the server as
// supporting them. Pass omitData to list updates without their data.
func (s *Server) SetSync(token string, updates, deletes []string, omitData bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncOK, s.syncToken, s.syncUpdates, s.syncDeletes, s.syncOmitData = true, token, updates, deletes, omitData
}

// RejectSync makes the server reject sync-collection again.
func (s *Server) RejectSync() {
	s.mu.Lock()
	s.syncOK = false
	s.mu.Unlock()
}

// FailAuth makes every request unauthorized, as a wrong password would.
func (s *Server) FailAuth() {
	s.mu.Lock()
	s.authFail = true
	s.mu.Unlock()
}

// EnableBearer arms bearer-token auth (Google's CalDAV endpoint accepts
// OAuth 2.0 bearer tokens only): requests must carry
// "Authorization: Bearer <token>" and are refused with basic auth. An
// empty token turns bearer auth off again, back to basic auth.
func (s *Server) EnableBearer(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bearerToken = token
}

// NoPrincipal makes principal discovery fail, as Google's endpoint does
// when asked at its root. Afterwards the account's documented collection
// (/<address>/events) answers calendar listings, the way Google documents
// it for clients that need a calendar collection rather than a principal.
func (s *Server) NoPrincipal(address string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noPrincipal = true
	s.noPrincipalUser = strings.ToLower(strings.TrimSpace(address))
}

// AuthStats reports how requests have been authenticated so far.
func (s *Server) AuthStats() AuthStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// Counts reports how many sync-collection and calendar-query requests the
// server has seen.
func (s *Server) Counts() (syncCalls, queryCalls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncCalls, s.queryCalls
}

// writeSyncResponse renders a sync-collection multistatus by hand.
func (s *Server) writeSyncResponse(w http.ResponseWriter, token string, updates, deletes []string, omitData bool) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">`)
	for _, p := range updates {
		obj, err := s.be.GetCalendarObject(context.Background(), p, nil)
		if err != nil {
			http.Error(w, "test server: "+err.Error(), http.StatusInternalServerError)
			return
		}
		b.WriteString(`<D:response><D:href>` + xmlEscape(p) + `</D:href><D:propstat><D:prop>`)
		b.WriteString(`<D:getetag>` + xmlEscape(obj.ETag) + `</D:getetag>`)
		if !omitData {
			var buf bytes.Buffer
			if err := ical.NewEncoder(&buf).Encode(obj.Data); err != nil {
				http.Error(w, "test server: "+err.Error(), http.StatusInternalServerError)
				return
			}
			b.WriteString(`<C:calendar-data>` + xmlEscape(buf.String()) + `</C:calendar-data>`)
		}
		b.WriteString(`</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`)
	}
	for _, p := range deletes {
		b.WriteString(`<D:response><D:href>` + xmlEscape(p) + `</D:href><D:status>HTTP/1.1 404 Not Found</D:status></D:response>`)
	}
	b.WriteString(`<D:sync-token>` + xmlEscape(token) + `</D:sync-token></D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = w.Write([]byte(b.String()))
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// --- in-memory backend for go-webdav's handler ---
//
// The handler infers resource types from path depth: "/me/" is the
// principal, "/me/calendars/" the home set, "/me/calendars/<name>/" a
// calendar and anything below it an object.

type memBackend struct {
	mu   sync.Mutex
	cals map[string]caldav.Calendar
	objs map[string][]caldav.CalendarObject // calendar path → objects

	// noPrincipalFn reports whether principal discovery currently fails
	// (scripted by Server.NoPrincipal); nil until the server wires it.
	noPrincipalFn func() bool
}

func newMemBackend() *memBackend {
	return &memBackend{cals: map[string]caldav.Calendar{}, objs: map[string][]caldav.CalendarObject{}}
}

func (b *memBackend) CurrentUserPrincipal(ctx context.Context) (string, error) {
	// noPrincipal is flipped on the server after Start; the backend reads
	// it through the server it belongs to (set below).
	if b.noPrincipalFn != nil && b.noPrincipalFn() {
		return "", errors.New("no principal here")
	}
	return "/me/", nil
}

func (b *memBackend) CalendarHomeSetPath(ctx context.Context) (string, error) {
	return "/me/calendars/", nil
}

func (b *memBackend) ListCalendars(ctx context.Context) ([]caldav.Calendar, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []caldav.Calendar
	for _, c := range b.cals {
		out = append(out, c)
	}
	return out, nil
}

func (b *memBackend) GetCalendar(ctx context.Context, path string) (*caldav.Calendar, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.cals[path]
	if !ok {
		return nil, errors.New("no such calendar")
	}
	return &c, nil
}

func (b *memBackend) CreateCalendar(ctx context.Context, calendar *caldav.Calendar) error {
	return errors.New("not supported")
}

func (b *memBackend) GetCalendarObject(ctx context.Context, path string, req *caldav.CalendarCompRequest) (*caldav.CalendarObject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, objs := range b.objs {
		for _, o := range objs {
			if o.Path == path {
				obj := o
				return &obj, nil
			}
		}
	}
	return nil, errors.New("no such object")
}

func (b *memBackend) ListCalendarObjects(ctx context.Context, path string, req *caldav.CalendarCompRequest) ([]caldav.CalendarObject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.objs[path], nil
}

func (b *memBackend) QueryCalendarObjects(ctx context.Context, path string, query *caldav.CalendarQuery) ([]caldav.CalendarObject, error) {
	return b.ListCalendarObjects(ctx, path, nil)
}

func (b *memBackend) PutCalendarObject(ctx context.Context, path string, calendar *ical.Calendar, opts *caldav.PutCalendarObjectOptions) (*caldav.CalendarObject, error) {
	return nil, errors.New("not supported")
}

func (b *memBackend) DeleteCalendarObject(ctx context.Context, path string) error { return nil }

package calsync

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"

	"github.com/geekgonecrazy/courier/store"
)

// ConnConfig is everything needed to reach a CalDAV account.
type ConnConfig struct {
	URL      string
	Username string
	Password string
	Timeout  time.Duration
}

// Object is one calendar resource (an .ics file) on the server.
type Object struct {
	Path string
	ETag string
	Data *ical.Calendar
}

// SyncResponse is one sync-collection result.
type SyncResponse struct {
	// Token to present on the next sync. Same as the requested token when
	// the server truncated its answer (see Engine.syncCollection).
	Token   string
	Updated []Object
	Deleted []string
}

// Client is the CalDAV surface the sync engine needs.
type Client interface {
	// Discover lists the account's event calendars.
	Discover(ctx context.Context) ([]store.CalendarSpec, error)
	// SyncCollection asks for everything changed since token (RFC 6578).
	// An empty token asks for the whole collection.
	SyncCollection(ctx context.Context, path, token string) (*SyncResponse, error)
	// FetchAll downloads every object of a collection with a full report.
	FetchAll(ctx context.Context, path string) ([]Object, error)
	// FetchOne downloads a single object (used when a sync-collection
	// response leaves the data out).
	FetchOne(ctx context.Context, path string) (Object, error)
}

// Dial builds a CalDAV client. The password is only used to authenticate
// requests; it never leaves this type.
func Dial(cfg ConnConfig) (Client, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	httpClient := &http.Client{Timeout: cfg.Timeout}
	c, err := caldav.NewClient(webdav.HTTPClientWithBasicAuth(httpClient, cfg.Username, cfg.Password), cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("caldav endpoint %q: %w", cfg.URL, err)
	}
	return &davClient{c: c}, nil
}

type davClient struct {
	c *caldav.Client
}

// Discover finds the calendar home set through the current user's principal
// (the RFC 6638 route) and lists the event calendars in it. Servers that
// host the home set directly at the endpoint are covered by the fallback.
func (d *davClient) Discover(ctx context.Context) ([]store.CalendarSpec, error) {
	home := ""
	if principal, err := d.c.FindCurrentUserPrincipal(ctx); err == nil {
		home, err = d.c.FindCalendarHomeSet(ctx, principal)
		if err != nil {
			home = ""
		}
	}
	cals, err := d.c.FindCalendars(ctx, home)
	if err != nil && len(cals) == 0 {
		return nil, fmt.Errorf("list calendars: %w", err)
	}
	var specs []store.CalendarSpec
	for _, cal := range cals {
		// Skip calendars that can't hold events (task-only, free/busy).
		if len(cal.SupportedComponentSet) > 0 && !containsFold(cal.SupportedComponentSet, "VEVENT") {
			continue
		}
		specs = append(specs, store.CalendarSpec{Path: cal.Path, Name: cal.Name, Desc: cal.Description, Color: cal.Color})
	}
	return specs, nil
}

func (d *davClient) SyncCollection(ctx context.Context, path, token string) (*SyncResponse, error) {
	resp, err := d.c.SyncCollection(ctx, path, &caldav.SyncQuery{
		SyncToken:   token,
		CompRequest: caldav.CalendarCompRequest{AllProps: true},
	})
	if err != nil {
		return nil, err
	}
	out := &SyncResponse{Token: resp.SyncToken}
	for _, co := range resp.Updated {
		out.Updated = append(out.Updated, Object{Path: co.Path, ETag: co.ETag, Data: co.Data})
	}
	out.Deleted = append(out.Deleted, resp.Deleted...)
	return out, nil
}

func (d *davClient) FetchAll(ctx context.Context, path string) ([]Object, error) {
	objs, err := d.c.QueryCalendar(ctx, path, &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{AllProps: true},
	})
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(objs))
	for _, co := range objs {
		out = append(out, Object{Path: co.Path, ETag: co.ETag, Data: co.Data})
	}
	return out, nil
}

func (d *davClient) FetchOne(ctx context.Context, path string) (Object, error) {
	co, err := d.c.GetCalendarObject(ctx, path)
	if err != nil {
		return Object{}, err
	}
	return Object{Path: co.Path, ETag: co.ETag, Data: co.Data}, nil
}

func containsFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

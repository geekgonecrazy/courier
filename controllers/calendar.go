package controllers

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/core/calsync"
	"github.com/geekgonecrazy/courier/core/scheduler"
	courierv1 "github.com/geekgonecrazy/courier/models/courier/v1"
	"github.com/geekgonecrazy/courier/store"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Defaults for event listings.
const (
	defaultEventLimit = 250
	maxEventLimit     = 1000
	// defaultEventWindow is how far ahead ListCalendarEvents looks when the
	// caller gives no end: two weeks of upcoming events.
	defaultEventWindow = 14 * 24 * time.Hour
)

// CalendarController implements courierv1.CalendarServiceServer.
type CalendarController struct {
	courierv1.UnimplementedCalendarServiceServer
	Store     store.Store
	Cal       *calsync.Engine
	Scheduler *scheduler.Scheduler
	Now       func() time.Time
}

func NewCalendarController(st store.Store, engine *calsync.Engine, sched *scheduler.Scheduler) *CalendarController {
	return &CalendarController{Store: st, Cal: engine, Scheduler: sched, Now: time.Now}
}

// --- accounts ---

func (c *CalendarController) ListCalendarAccounts(ctx context.Context, _ *courierv1.ListCalendarAccountsRequest) (*courierv1.ListCalendarAccountsResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := c.Store.CalendarAccounts().List(ctx, uid)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list calendar accounts: %v", err)
	}
	out := make([]*courierv1.CalendarAccount, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, calendarAccountToProto(a))
	}
	return &courierv1.ListCalendarAccountsResponse{Accounts: out}, nil
}

func (c *CalendarController) GetCalendarAccount(ctx context.Context, req *courierv1.GetCalendarAccountRequest) (*courierv1.GetCalendarAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := c.Store.CalendarAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	return &courierv1.GetCalendarAccountResponse{Account: calendarAccountToProto(a)}, nil
}

func (c *CalendarController) CreateCalendarAccount(ctx context.Context, req *courierv1.CreateCalendarAccountRequest) (*courierv1.CreateCalendarAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.GetPassword()) == "" {
		return nil, status.Error(codes.InvalidArgument, "password is required")
	}
	p, err := validateCalendarSettings(req.GetLabel(), req.GetUrl(), req.GetUsername())
	if err != nil {
		return nil, err
	}
	enc, err := c.Cal.Secrets.Encrypt([]byte(req.GetPassword()))
	if err != nil {
		return nil, status.Errorf(codes.Internal, "encrypt password: %v", err)
	}
	id, err := c.Store.CalendarAccounts().Create(ctx, &store.CalendarAccount{
		UserID: uid, Label: p.Label, URL: p.URL, Username: p.Username, PasswordEnc: enc,
		Enabled: !req.GetDisabled(), CreatedAt: c.Now(),
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "create calendar account: %v", err)
	}
	if c.Scheduler != nil {
		c.Scheduler.Ensure(id, 0)
	}
	a, err := c.Store.CalendarAccounts().Get(ctx, uid, id)
	if err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	return &courierv1.CreateCalendarAccountResponse{Account: calendarAccountToProto(a)}, nil
}

func (c *CalendarController) UpdateCalendarAccount(ctx context.Context, req *courierv1.UpdateCalendarAccountRequest) (*courierv1.UpdateCalendarAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.CalendarAccounts().Get(ctx, uid, req.GetId()); err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	p, err := validateCalendarSettings(req.GetLabel(), req.GetUrl(), req.GetUsername())
	if err != nil {
		return nil, err
	}
	if req.GetPassword() != "" {
		if p.PasswordEnc, err = c.Cal.Secrets.Encrypt([]byte(req.GetPassword())); err != nil {
			return nil, status.Errorf(codes.Internal, "encrypt password: %v", err)
		}
	}
	p.Enabled = !req.GetDisabled()
	if err := c.Store.CalendarAccounts().Update(ctx, uid, req.GetId(), p); err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	if c.Scheduler != nil {
		if p.Enabled {
			c.Scheduler.Ensure(req.GetId(), 0)
			_ = c.Scheduler.Trigger(context.Background(), req.GetId(), 0)
		} else {
			c.Scheduler.Remove(req.GetId())
		}
	}
	a, err := c.Store.CalendarAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	return &courierv1.UpdateCalendarAccountResponse{Account: calendarAccountToProto(a)}, nil
}

func (c *CalendarController) DeleteCalendarAccount(ctx context.Context, req *courierv1.DeleteCalendarAccountRequest) (*courierv1.DeleteCalendarAccountResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if c.Scheduler != nil {
		c.Scheduler.Remove(req.GetId())
	}
	if err := c.Store.CalendarAccounts().Delete(ctx, uid, req.GetId()); err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	return &courierv1.DeleteCalendarAccountResponse{}, nil
}

func (c *CalendarController) TriggerCalendarSync(ctx context.Context, req *courierv1.TriggerCalendarSyncRequest) (*courierv1.TriggerCalendarSyncResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	a, err := c.Store.CalendarAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	if !a.Enabled {
		return nil, status.Error(codes.FailedPrecondition, "calendar account is disabled")
	}
	if c.Scheduler != nil {
		c.Scheduler.Ensure(req.GetId(), 0)
		// ErrTimeout only means the sync is still running; the account row
		// shows that and the sync finishes in the background.
		if err := c.Scheduler.Trigger(ctx, req.GetId(), triggerWait); err != nil && ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
	} else if _, err := c.Cal.Sync(ctx, req.GetId()); err != nil {
		return nil, status.Errorf(codes.Internal, "sync: %v", err)
	}
	a, err = c.Store.CalendarAccounts().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	return &courierv1.TriggerCalendarSyncResponse{Account: calendarAccountToProto(a)}, nil
}

// validateCalendarSettings normalizes a CalDAV account's settings.
func validateCalendarSettings(label, rawURL, username string) (store.CalendarAccountPatch, error) {
	p := store.CalendarAccountPatch{Label: strings.TrimSpace(label), URL: strings.TrimSpace(rawURL), Username: strings.TrimSpace(username)}
	u, err := url.Parse(p.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return p, status.Error(codes.InvalidArgument, "url must be an http(s) CalDAV endpoint, e.g. https://caldav.icloud.com/")
	}
	if p.Username == "" {
		return p, status.Error(codes.InvalidArgument, "username is required")
	}
	if p.Label == "" {
		p.Label = p.Username
	}
	return p, nil
}

// --- calendars and events ---

func (c *CalendarController) ListCalendars(ctx context.Context, req *courierv1.ListCalendarsRequest) (*courierv1.ListCalendarsResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.CalendarAccounts().Get(ctx, uid, req.GetAccountId()); err != nil {
		return nil, mapStoreErr(err, "calendar account")
	}
	cals, err := c.Store.Calendars().List(ctx, uid, req.GetAccountId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list calendars: %v", err)
	}
	out := make([]*courierv1.Calendar, 0, len(cals))
	for _, cal := range cals {
		out = append(out, calendarToProto(cal))
	}
	return &courierv1.ListCalendarsResponse{Calendars: out}, nil
}

func (c *CalendarController) ListCalendarEvents(ctx context.Context, req *courierv1.ListCalendarEventsRequest) (*courierv1.ListCalendarEventsResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Store.Calendars().Get(ctx, uid, req.GetCalendarId()); err != nil {
		return nil, mapStoreErr(err, "calendar")
	}
	// Default window: the last 24 hours through the end of the next two
	// weeks. Starting a day back keeps "today" complete whatever the
	// caller's time zone: an all-day event is stored at UTC midnight, and
	// by evening UTC midnight is already in the past.
	from := c.Now().UTC().Add(-24 * time.Hour)
	to := from.Add(defaultEventWindow + 24*time.Hour)
	if req.GetFrom() != nil {
		from = req.GetFrom().AsTime()
	}
	if req.GetTo() != nil {
		to = req.GetTo().AsTime()
	}
	if !to.After(from) {
		return nil, status.Error(codes.InvalidArgument, "to must be after from")
	}
	limit := req.GetLimit()
	if limit <= 0 {
		limit = defaultEventLimit
	}
	if limit > maxEventLimit {
		limit = maxEventLimit
	}
	events, err := c.Store.CalendarEvents().List(ctx, uid, req.GetCalendarId(), from, to, limit)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list events: %v", err)
	}
	recurring, err := c.Store.CalendarEvents().ListRecurring(ctx, uid, req.GetCalendarId())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "list repeating events: %v", err)
	}
	return &courierv1.ListCalendarEventsResponse{Events: listEventEntries(events, recurring, from, to, limit)}, nil
}

// eventEntry is one thing on a calendar: an event, or one instance of a
// repeating event.
type eventEntry struct {
	start      time.Time
	id         int64
	event      *store.CalendarEvent
	occurrence bool
}

// listEventEntries builds what a time window shows. A repeating event is
// stored once, at its first start, so it is left out of the plain listing and
// added back once for each instance that falls in the window. An overridden
// instance is an event of its own and takes the place of the instance it
// replaces.
func listEventEntries(events, recurring []*store.CalendarEvent, from, to time.Time, limit int32) []*courierv1.CalendarEvent {
	var exceptions []*store.CalendarEvent
	for _, e := range events {
		if e.RecurrenceID != "" {
			exceptions = append(exceptions, e)
		}
	}
	repeating := make(map[int64]bool, len(recurring))
	for _, e := range recurring {
		repeating[e.ID] = true
	}
	entries := make([]eventEntry, 0, len(events))
	for _, e := range events {
		if !repeating[e.ID] {
			entries = append(entries, eventEntry{start: e.StartAt, id: e.ID, event: e})
		}
	}
	for _, e := range recurring {
		for _, at := range calsync.ExpandRecurring(e, exceptions, from, to, int(limit)) {
			instance := *e
			instance.StartAt, instance.EndAt = at.Start, at.End
			entries = append(entries, eventEntry{start: at.Start, id: e.ID, event: &instance, occurrence: true})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].start.Equal(entries[j].start) {
			return entries[i].id < entries[j].id
		}
		return entries[i].start.Before(entries[j].start)
	})
	if int32(len(entries)) > limit {
		entries = entries[:limit]
	}
	out := make([]*courierv1.CalendarEvent, 0, len(entries))
	for _, entry := range entries {
		out = append(out, calendarEventToProto(entry.event, entry.occurrence))
	}
	return out
}

func (c *CalendarController) GetCalendarEvent(ctx context.Context, req *courierv1.GetCalendarEventRequest) (*courierv1.GetCalendarEventResponse, error) {
	uid, err := userID(ctx)
	if err != nil {
		return nil, err
	}
	e, err := c.Store.CalendarEvents().Get(ctx, uid, req.GetId())
	if err != nil {
		return nil, mapStoreErr(err, "event")
	}
	return &courierv1.GetCalendarEventResponse{Event: calendarEventToProto(e, false)}, nil
}

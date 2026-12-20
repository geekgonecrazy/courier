package calsync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/store"
)

var (
	ErrAccountNotFound = errors.New("calendar account not found")
	ErrAccountDisabled = errors.New("calendar account is disabled")
)

// SyncResult reports what one sync pass did.
type SyncResult struct {
	Calendars int // calendars synced without error
	Events    int // events stored (new or changed)
	Removed   int // events removed
	Duration  time.Duration
}

// Engine syncs CalDAV accounts into the store.
type Engine struct {
	Store   store.Store
	Secrets *secret.Box
	Logger  *slog.Logger
	Now     func() time.Time
	// RequestTimeout bounds each HTTP request to the CalDAV server.
	RequestTimeout time.Duration
	// Tokens supplies the access tokens of accounts that sign in with Google
	// (store.AuthTypeGoogle). Nil: such accounts cannot connect.
	Tokens google.TokenSource
}

func NewEngine(st store.Store, secrets *secret.Box, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Engine{Store: st, Secrets: secrets, Logger: logger, Now: time.Now}
}

// Sync runs one pass for an account. The outcome, error message included, is
// recorded on the account row either way.
func (e *Engine) Sync(ctx context.Context, accountID int64) (*SyncResult, error) {
	acct, err := e.Store.CalendarAccounts().GetForSync(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	}
	if !acct.Enabled {
		return nil, ErrAccountDisabled
	}
	cfg, err := e.connConfig(acct)
	if err != nil {
		return nil, err
	}
	client, err := Dial(cfg)
	if err != nil {
		return nil, err
	}

	start := e.Now()
	_ = e.Store.CalendarAccounts().SetSyncing(ctx, accountID, true)
	res := &SyncResult{}
	syncErr := e.sync(ctx, acct.ID, client, res)
	res.Duration = e.Now().Sub(start)

	errMsg := ""
	if syncErr != nil {
		errMsg = syncErr.Error()
		var te *tokenError
		if errors.As(syncErr, &te) {
			// The token could not be obtained: say why, not through which
			// request it showed.
			errMsg = te.Error()
		}
		e.Logger.Warn("calendar sync failed", "account_id", accountID, "err", syncErr)
	} else {
		e.Logger.Debug("calendar sync done", "account_id", accountID, "calendars", res.Calendars,
			"events", res.Events, "removed", res.Removed, "duration", res.Duration)
	}
	_ = e.Store.CalendarAccounts().RecordSync(ctx, accountID, e.Now(), errMsg)
	return res, syncErr
}

// connConfig builds the connection configuration of an account: a password
// account authenticates with basic auth, a Google account with an access
// token fetched from its encrypted refresh token as requests are made.
func (e *Engine) connConfig(acct *store.CalendarAccount) (ConnConfig, error) {
	cfg := ConnConfig{URL: acct.URL, Username: acct.Username, Timeout: e.RequestTimeout}
	if acct.AuthType.IsGoogle() {
		if e.Tokens == nil {
			return ConnConfig{}, errors.New("cannot connect a Google account: this server has no Google token source")
		}
		cfg.AccessToken = func(ctx context.Context) (string, error) { return e.Tokens.AccessToken(ctx, acct.PasswordEnc) }
		cfg.HomeSetFallback = google.CalDAVEventsPath(acct.Email)
		return cfg, nil
	}
	password, err := e.Secrets.Decrypt(acct.PasswordEnc)
	if err != nil {
		return ConnConfig{}, fmt.Errorf("decrypt password for account %d: %w", acct.ID, err)
	}
	cfg.Password = string(password)
	return cfg, nil
}

func (e *Engine) sync(ctx context.Context, accountID int64, client Client, res *SyncResult) error {
	specs, err := client.Discover(ctx)
	if err != nil {
		return fmt.Errorf("discover calendars: %w", err)
	}
	cals, err := e.Store.Calendars().SyncList(ctx, accountID, specs)
	if err != nil {
		return fmt.Errorf("record calendars: %w", err)
	}
	var errs []error
	for _, cal := range cals {
		n, removed, err := e.syncCalendar(ctx, client, accountID, cal)
		if err == nil {
			res.Calendars++
			res.Events += n
			res.Removed += removed
		} else {
			errs = append(errs, fmt.Errorf("%s: %w", calTitle(cal), err))
			if ctx.Err() != nil {
				break
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return ctx.Err()
}

// syncCalendar brings one calendar up to date and returns how many events
// were stored and removed.
func (e *Engine) syncCalendar(ctx context.Context, client Client, accountID int64, cal *store.Calendar) (int, int, error) {
	now := e.Now().UTC()
	stored, removed := 0, 0

	storeObjects := func(objs []Object) error {
		for _, obj := range objs {
			if obj.Data == nil {
				// The server listed the object without its data.
				full, err := client.FetchOne(ctx, obj.Path)
				if err != nil {
					return fmt.Errorf("fetch %s: %w", obj.Path, err)
				}
				obj.Data = full.Data
			}
			events, err := objectEvents(obj, accountID, cal.ID, now)
			if err != nil {
				return fmt.Errorf("parse %s: %w", obj.Path, err)
			}
			for _, ev := range events {
				if err := e.Store.CalendarEvents().Upsert(ctx, ev); err != nil {
					return err
				}
				stored++
			}
		}
		return nil
	}

	resp, err := e.syncCollection(ctx, client, cal)
	if err == nil {
		if err := e.Store.CalendarEvents().DeleteByPaths(ctx, cal.ID, resp.Deleted); err != nil {
			return stored, removed, err
		}
		removed = len(resp.Deleted)
		if err := storeObjects(resp.Updated); err != nil {
			return stored, removed, err
		}
		// An empty token means the server won't do incremental sync; the
		// next pass falls through to a full report again.
		if resp.Token != "" {
			return stored, removed, e.Store.Calendars().SetSyncToken(ctx, cal.ID, resp.Token, now)
		}
		return stored, removed, e.Store.Calendars().Touch(ctx, cal.ID, now)
	}
	// No sync-collection (unsupported, or the token expired): full report.
	objs, ferr := client.FetchAll(ctx, cal.Path)
	if ferr != nil {
		return stored, removed, fmt.Errorf("sync-collection: %v (fallback to full report: %v)", err, ferr)
	}
	if err := e.Store.CalendarEvents().DeleteAllForCalendar(ctx, cal.ID); err != nil {
		return stored, removed, err
	}
	if err := storeObjects(objs); err != nil {
		return stored, removed, err
	}
	return stored, 0, e.Store.Calendars().Touch(ctx, cal.ID, now)
}

// syncCollection asks the server for everything changed since the calendar's
// sync token. An empty token requests the whole collection.
//
// When a server truncates a long answer it returns the *requested* token
// (RFC 6578 §3.6); that is indistinguishable from "nothing changed since
// this token", so the result is taken as complete and the next sync pass
// simply asks again with the same token. Nothing is lost, only deferred.
func (e *Engine) syncCollection(ctx context.Context, client Client, cal *store.Calendar) (*SyncResponse, error) {
	resp, err := client.SyncCollection(ctx, cal.Path, cal.SyncToken)
	if err != nil {
		return nil, err
	}
	if resp.Token == "" {
		// Keep the old token so the next pass asks for the same range
		// rather than starting over.
		resp.Token = cal.SyncToken
	}
	return resp, nil
}

func calTitle(cal *store.Calendar) string {
	if cal.Name != "" {
		return cal.Name
	}
	return cal.Path
}

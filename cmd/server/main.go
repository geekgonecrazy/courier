package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/controllers"
	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/calsync"
	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/core/mailsync"
	"github.com/geekgonecrazy/courier/core/metrics"
	"github.com/geekgonecrazy/courier/core/scheduler"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/router"
	"github.com/geekgonecrazy/courier/store"
	"github.com/geekgonecrazy/courier/store/sqlite"
	"github.com/geekgonecrazy/courier/webfs"
)

// backfillDelay is how soon a mail account with older messages still to
// download is synced again, instead of waiting for the regular poll.
const backfillDelay = 3 * time.Second

func main() {
	configPath := flag.String("config", "config.yaml", "path to config.yaml")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}

	logger := newLogger(cfg.Log)

	st, err := sqlite.Open(cfg.Database.Path)
	if err != nil {
		logger.Error("open db", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	cookieOpts := controllers.CookieOptions{
		Domain: cfg.Auth.CookieDomain,
		Secure: cfg.Auth.CookieSecure,
	}
	keys, err := auth.LoadKeySet(cfg.Auth.JWTPrivateKey)
	if err != nil {
		logger.Error("load signing key", "err", err)
		os.Exit(1)
	}
	box, err := secret.New(cfg.Mail.EncryptionKey)
	if err != nil {
		logger.Error("load encryption key", "err", err)
		os.Exit(1)
	}
	issuer := router.Issuer(cfg.Server.PublicURL)
	authCtrl := controllers.NewAuthController(st, keys, issuer, cfg.Auth, cookieOpts)

	// Google sign-in: one OAuth client and one token source, shared by the
	// mail and the calendar half of every Google account. Without a client
	// id nothing is configured and Google accounts cannot connect.
	googleCredentials := google.Credentials{
		ClientID: cfg.Google.ClientID, ClientSecret: cfg.Google.ClientSecret, RedirectURI: cfg.Google.RedirectURI,
	}
	googleTokens := google.NewTokens(googleCredentials, google.GoogleEndpoints(), box, nil)

	mailEngine := mailsync.NewEngine(st, box, mailsync.Config{
		InitialFetch:   cfg.Mail.InitialFetch,
		BackfillPage:   cfg.Mail.BackfillPage,
		ConnectTimeout: cfg.Mail.ConnectTimeout,
	}, logger)
	mailEngine.Tokens = googleTokens
	calendarEngine := calsync.NewEngine(st, box, logger)
	calendarEngine.RequestTimeout = 30 * time.Second
	calendarEngine.Tokens = googleTokens
	mailCtrl := controllers.NewMailController(st, mailEngine, nil, cfg.Mail)
	calendarCtrl := controllers.NewCalendarController(st, calendarEngine, nil)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Background syncs: one job per enabled account, polled on its interval
	// and continuing quickly while mail is still backfilling.
	mailSched := scheduler.New(mailRunner(mailEngine, cfg.Mail), logger, backfillDelay)
	calendarSched := scheduler.New(calendarRunner(calendarEngine, cfg.Calendar), logger, time.Second)
	mailCtrl.Scheduler, calendarCtrl.Scheduler = mailSched, calendarSched
	mailSched.Start(ctx)
	calendarSched.Start(ctx)
	startJobs(ctx, logger, mailSched, "mail", mailJobIDs(st))
	startJobs(ctx, logger, calendarSched, "calendar", calendarJobIDs(st))
	go reapIdleConnections(ctx, mailEngine)
	// Messages stored before List-Unsubscribe detection existed need their
	// headers scanned once; do it in the background so old mail becomes
	// searchable for unsubscribe actions without blocking syncs.
	go backfillMailUnsubscribes(ctx, logger, mailEngine, st)

	// A Google sign-in that was started but never finished (the browser was
	// closed, the server restarted) has expired by now; drop it.
	if n, err := st.Google().DeleteExpiredSignIns(ctx, time.Now()); err != nil {
		logger.Warn("could not drop expired Google sign-ins", "err", err)
	} else if n > 0 {
		logger.Info("dropped expired Google sign-ins", "count", n)
	}
	googleSignIn := &google.SignIn{
		Store: st, Secrets: box, Tokens: googleTokens,
		Credentials: googleCredentials, Endpoints: google.GoogleEndpoints(),
		Logger: logger,
		// A new pair of accounts starts syncing right away.
		OnConnect: func(mailID, calID int64) {
			mailEngine.Pool.Forget(mailID)
			mailSched.Ensure(mailID, 0)
			calendarSched.Ensure(calID, 0)
		},
	}

	handler, err := router.New(ctx, router.Deps{
		Cfg:        cfg,
		Logger:     logger,
		Keys:       keys,
		Auth:       authCtrl,
		Mail:       mailCtrl,
		Calendar:   calendarCtrl,
		Google:     googleSignIn,
		StaticRoot: webfs.FS(),
		BuildID:    webfs.BuildID,
	})
	if err != nil {
		logger.Error("build router", "err", err)
		os.Exit(1)
	}

	// Bind every address before serving any of them, so that an address
	// that cannot be bound is reported at startup rather than leaving the
	// server half-reachable.
	listeners, err := listenAll(cfg.Server.Address)
	if err != nil {
		logger.Error("could not listen", "addresses", cfg.Server.Address.String(), "err", err)
		os.Exit(1)
	}
	var servers []*http.Server
	for i, addr := range cfg.Server.Address {
		srv := &http.Server{
			Addr:         addr,
			Handler:      handler,
			ReadTimeout:  cfg.Server.ReadTimeout,
			WriteTimeout: cfg.Server.WriteTimeout,
		}
		servers = append(servers, srv)
		logger.Info("listening", "address", addr)
		go func(srv *http.Server, ln net.Listener) {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("server error", "address", srv.Addr, "err", err)
				cancel()
			}
		}(srv, listeners[i])
	}

	// Internal listener: /health, /health/ready, /metrics. Bind to a separate
	// address so it can be firewalled off from external traffic. An empty
	// internal_address disables the listener entirely.
	var internalSrv *http.Server
	if cfg.Server.InternalAddress != "" {
		internalSrv = &http.Server{
			Addr: cfg.Server.InternalAddress,
			Handler: router.NewInternal(router.InternalDeps{
				DB:             st,
				MetricsHandler: metrics.Handler(),
			}),
			ReadTimeout:  cfg.Server.ReadTimeout,
			WriteTimeout: cfg.Server.WriteTimeout,
		}
		logger.Info("internal listening", "address", cfg.Server.InternalAddress)
		go func() {
			if err := internalSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("internal server error", "err", err)
				cancel()
			}
		}()
	}

	<-ctx.Done()
	logger.Info("shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer shutdownCancel()
	for _, srv := range servers {
		_ = srv.Shutdown(shutdownCtx)
	}
	if internalSrv != nil {
		_ = internalSrv.Shutdown(shutdownCtx)
	}
	mailSched.Stop()
	calendarSched.Stop()
	mailEngine.Close()
}

// listenAll binds every address and returns the listeners in the same
// order. When one of them cannot be bound, the ones already bound are closed
// again and an error naming the address is returned.
func listenAll(addresses config.AddressList) ([]net.Listener, error) {
	listeners := make([]net.Listener, 0, len(addresses))
	for _, addr := range addresses {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return nil, fmt.Errorf("%s: %w", addr, err)
		}
		listeners = append(listeners, ln)
	}
	return listeners, nil
}

// mailJobIDs lists the ids of the enabled mail accounts.
func mailJobIDs(st store.Store) func(context.Context) ([]int64, error) {
	return func(ctx context.Context) ([]int64, error) {
		accts, err := st.MailAccounts().ListEnabled(ctx)
		ids := make([]int64, 0, len(accts))
		for _, a := range accts {
			ids = append(ids, a.ID)
		}
		return ids, err
	}
}

// calendarJobIDs lists the ids of the enabled calendar accounts.
func calendarJobIDs(st store.Store) func(context.Context) ([]int64, error) {
	return func(ctx context.Context) ([]int64, error) {
		accts, err := st.CalendarAccounts().ListEnabled(ctx)
		ids := make([]int64, 0, len(accts))
		for _, a := range accts {
			ids = append(ids, a.ID)
		}
		return ids, err
	}
}

// startJobs schedules a sync job for every enabled account.
func startJobs(ctx context.Context, logger *slog.Logger, sched *scheduler.Scheduler, kind string,
	list func(context.Context) ([]int64, error)) {
	ids, err := list(ctx)
	if err != nil {
		logger.Error("list accounts for background sync", "kind", kind, "err", err)
		return
	}
	for _, id := range ids {
		sched.Ensure(id, 0)
	}
	logger.Info("background sync scheduled", "kind", kind, "accounts", len(ids))
}

// mailRunner is one mail sync pass; it returns the delay until the next.
func mailRunner(engine *mailsync.Engine, cfg config.MailConfig) scheduler.Run {
	return func(ctx context.Context, id int64) time.Duration {
		ctx, cancel := context.WithTimeout(ctx, cfg.SyncTimeout)
		defer cancel()
		res, err := engine.Sync(ctx, id)
		switch {
		case errors.Is(err, mailsync.ErrAccountNotFound), errors.Is(err, mailsync.ErrAccountDisabled):
			return 0 // stop this job
		case err != nil:
			return cfg.PollInterval
		}
		if res.Backlog > 0 {
			return backfillDelay
		}
		return cfg.PollInterval
	}
}

func calendarRunner(engine *calsync.Engine, cfg config.CalendarConfig) scheduler.Run {
	return func(ctx context.Context, id int64) time.Duration {
		ctx, cancel := context.WithTimeout(ctx, cfg.SyncTimeout)
		defer cancel()
		_, err := engine.Sync(ctx, id)
		switch {
		case errors.Is(err, calsync.ErrAccountNotFound), errors.Is(err, calsync.ErrAccountDisabled):
			return 0
		case err != nil:
			return cfg.PollInterval
		}
		return cfg.PollInterval
	}
}

// backfillMailUnsubscribes scans stored messages of every enabled mail account
// that have not yet had their unsubscribe headers examined. Ordinary new mail
// is scanned as it syncs; this is the one-time catch-up for existing mail.
func backfillMailUnsubscribes(ctx context.Context, logger *slog.Logger, engine *mailsync.Engine, st store.Store) {
	accounts, err := st.MailAccounts().ListEnabled(ctx)
	if err != nil {
		logger.Warn("could not list accounts for unsubscribe scan", "err", err)
		return
	}
	total := 0
	for _, acct := range accounts {
		if ctx.Err() != nil {
			return
		}
		n, err := engine.BackfillUnsubscribeMetadata(ctx, acct.ID)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("could not scan mail for unsubscribe headers", "account_id", acct.ID, "err", err)
			}
			continue
		}
		total += n
	}
	if total > 0 {
		logger.Info("scanned existing mail for unsubscribe headers", "messages", total)
	}
}

// reapIdleConnections closes pooled IMAP connections nobody has used for a
// while, so they aren't left half-open after a server times them out.
func reapIdleConnections(ctx context.Context, engine *mailsync.Engine) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			engine.Pool.CloseIdle(engine.Pool.IdleTTL())
		}
	}
}

func newLogger(c config.LogConfig) *slog.Logger {
	level := slog.LevelInfo
	switch c.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

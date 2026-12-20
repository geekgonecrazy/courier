// Package router builds the top-level http.Handler.
//
// Wire diagram:
//
//	  HTTP request
//	       │
//	       ▼
//	┌─────────────────┐
//	│  middleware     │  RequestID, Metrics, Logging, Recover, Auth
//	│  stack          │
//	└─────────────────┘
//	       │
//	       ▼  (path == /v1/* )      (else)
//	┌─────────────┐         ┌─────────────────────┐
//	│ gateway mux │         │ embedded SPA static │
//	│ (in-process │         │ (webfs/dist/...)    │
//	│  to gRPC)   │         └─────────────────────┘
//	└─────────────┘
package router

import (
	"context"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/metadata"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/controllers"
	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/google"
	"github.com/geekgonecrazy/courier/mcp"
	courierv1 "github.com/geekgonecrazy/courier/models/courier/v1"
	"github.com/geekgonecrazy/courier/router/middleware"
)

type Deps struct {
	Cfg        config.Config
	Logger     *slog.Logger
	Keys       *auth.KeySet // ES256 signing keys (also published via JWKS)
	Auth       *controllers.AuthController
	Mail       *controllers.MailController
	Calendar   *controllers.CalendarController
	// Google runs "Sign in with Google" (core/google); nil when the server
	// was built without it (never in main, but tests wire partial Deps).
	Google     *google.SignIn
	StaticRoot fs.FS  // expected to point at the built SvelteKit app's root (with index.html at root)
	BuildID    string // build stamp, exposed as X-Build-Id (empty = not stamped)
}

// New builds the http.Handler.
func New(ctx context.Context, d Deps) (http.Handler, error) {
	gwMux := runtime.NewServeMux(
		runtime.WithMetadata(extractAuthMetadata),
		runtime.WithOutgoingHeaderMatcher(outgoingHeaderMatcher),
		runtime.WithErrorHandler(runtime.DefaultHTTPErrorHandler),
	)

	if err := courierv1.RegisterAuthServiceHandlerServer(ctx, gwMux, d.Auth); err != nil {
		return nil, err
	}
	if err := courierv1.RegisterMailServiceHandlerServer(ctx, gwMux, d.Mail); err != nil {
		return nil, err
	}
	if err := courierv1.RegisterCalendarServiceHandlerServer(ctx, gwMux, d.Calendar); err != nil {
		return nil, err
	}

	root := http.NewServeMux()
	root.Handle("/v1/", buildIdHeader(gwMux, d.BuildID))
	root.Handle("/", spaHandler(d.StaticRoot, d.BuildID, d.Logger))

	// OAuth authorization server + MCP endpoint.
	oauth := &OAuthServer{
		Store:  d.Auth.Store,
		Keys:   d.Keys,
		Cfg:    d.Cfg,
		Logger: d.Logger,
	}
	root.HandleFunc("GET /.well-known/oauth-protected-resource", oauth.handleProtectedResourceMetadata)
	root.HandleFunc("GET /.well-known/oauth-authorization-server", oauth.handleAuthorizationServerMetadata)
	root.HandleFunc("GET /.well-known/jwks.json", oauth.handleJWKS)
	root.HandleFunc("POST /oauth/register", oauth.handleRegister)
	root.HandleFunc("GET /oauth/authorize", oauth.handleAuthorize)
	root.HandleFunc("POST /oauth/consent", oauth.handleConsent)
	root.HandleFunc("GET /oauth/client-info", oauth.handleClientInfo)
	root.HandleFunc("POST /oauth/token", oauth.handleToken)
	root.HandleFunc("POST /oauth/revoke", oauth.handleRevoke)

	// "Sign in with Google": the browser goes out from start and comes
	// back to the callback (the redirect URI configured for the OAuth
	// client). The callback may be reached without a Courier session (the
	// sign-in doubles as the first sign-in), so it is public.
	if d.Google != nil {
		g := &googleRoutes{signin: d.Google}
		root.HandleFunc("POST /v1/google/start", g.start)
		root.HandleFunc("GET /v1/google/callback", g.callback)
	}

	if d.Cfg.MCP.Enabled {
		mcpServer := mcp.New(d.Mail, d.Calendar, d.Logger)
		issuer, resource := Issuer(d.Cfg.Server.PublicURL), MCPResourceURI(d.Cfg.Server.PublicURL)
		handler := mcpsdk.NewStreamableHTTPHandler(
			func(*http.Request) *mcpsdk.Server { return mcpServer },
			&mcpsdk.StreamableHTTPOptions{
				// Stateless: one JSON-RPC exchange per POST, ephemeral session,
				// no session store. Required for spec version 2026-07-28+.
				Stateless:    true,
				JSONResponse: true,
			},
		)
		root.Handle("/mcp", middleware.MCPAuth(d.Keys, issuer, resource, issuer+"/.well-known/oauth-protected-resource")(handler))
	}

	// Endpoints that manage their own auth (or are public by design); the
	// cookie-Auth middleware skips them so metrics aren't polluted by
	// missing-cookie noise.
	publicPaths := []string{
		"/v1/auth/",
		"/v1/google/",
		"/.well-known/",
		"/oauth/register",
		"/oauth/token",
		"/oauth/revoke",
		"/oauth/authorize",
		"/oauth/consent",
		"/oauth/client-info",
	}

	stack := chain(
		middleware.RequestID,
		middleware.Metrics,
		middleware.Logging(d.Logger),
		middleware.Recover(d.Logger),
		middleware.Auth(d.Keys, publicPaths),
	)

	return stack(root), nil
}

func chain(mws ...func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(h http.Handler) http.Handler {
		// Apply in reverse so the first listed runs outermost.
		for i := len(mws) - 1; i >= 0; i-- {
			h = mws[i](h)
		}
		return h
	}
}

// extractAuthMetadata copies cookies + user_id (if previously authed by middleware)
// + user-agent into the gRPC incoming metadata for the in-process handler.
func extractAuthMetadata(ctx context.Context, req *http.Request) metadata.MD {
	md := metadata.MD{}

	// User ID injected by Auth middleware → into context.
	if uid, ok := userIDFromCtx(ctx); ok {
		md.Set("auth-user-id", itoa(uid))
	}
	// Cookies → into metadata (refresh endpoint reads these).
	if c, err := req.Cookie(controllers.CookieAccessToken); err == nil {
		md.Set(controllers.MDAccessTokenKey, c.Value)
	}
	if c, err := req.Cookie(controllers.CookieRefreshToken); err == nil {
		md.Set(controllers.MDRefreshTokenKey, c.Value)
	}
	if ua := req.UserAgent(); ua != "" {
		md.Set(controllers.MDUserAgentKey, ua)
	}
	return md
}

// outgoingHeaderMatcher allows Set-Cookie to pass straight through to the HTTP response.
func outgoingHeaderMatcher(s string) (string, bool) {
	if strings.EqualFold(s, "set-cookie") {
		return "Set-Cookie", true
	}
	return "", false
}

// userIDFromCtx reads the user_id auth context value, if present.
func userIDFromCtx(ctx context.Context) (int64, bool) {
	// Late binding: avoid pulling core/auth ctx key into this file. We import via
	// a small helper to keep the dep direction clean.
	return ctxUserID(ctx)
}

// buildIdHeader stamps every response with the deploy's build ID. Clients
// compare it to their own build and self-upgrade when it differs (see
// web/src/lib/api/client.ts).
func buildIdHeader(next http.Handler, buildID string) http.Handler {
	if buildID == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Build-Id", buildID)
		next.ServeHTTP(w, r)
	})
}

// spaHandler serves the SvelteKit static build from staticFS, falling back
// to index.html for any path not found (so client-side routes work on hard
// reload). Paths that look like real assets (contain a dot) get a clean 404
// instead — a missing .js/.png must never be answered with HTML. That
// matters for stale service-worker registrations: a worker whose script was
// removed would otherwise be handed index.html as its script (MIME error),
// and script-update checks would never cleanly fail.
func spaHandler(staticFS fs.FS, buildID string, logger *slog.Logger) http.Handler {
	if staticFS == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "frontend not built; run: cd web && npm run build", http.StatusServiceUnavailable)
		})
	}
	fileServer := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(r.URL.Path, "/")
		if clean == "" {
			clean = "index.html"
		}
		// Cache policy (matters for PWA updates — iOS caches aggressively):
		//   - service-worker.js and index.html must revalidate every time. A
		//     cached service-worker.js is exactly how installs get stuck on an
		//     old version: update checks receive the stale worker, which keeps
		//     serving the stale precached shell.
		//   - /_app/immutable/ files are content-hashed, so they can be cached
		//     forever.
		switch {
		case clean == "service-worker.js" || clean == "index.html":
			w.Header().Set("Cache-Control", "no-cache")
		case strings.HasPrefix(clean, "_app/immutable/"):
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		if buildID != "" {
			w.Header().Set("X-Build-Id", buildID)
		}
		if _, err := fs.Stat(staticFS, clean); err != nil {
			if strings.Contains(clean, ".") {
				logger.Warn("static asset not found", "path", clean)
				http.NotFound(w, r)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

package middleware

import (
	"net/http"
	"strings"
	"time"

	"github.com/geekgonecrazy/courier/core/auth"
)

// MCPAuth authenticates MCP requests via `Authorization: Bearer <jwt>`.
// The token must be an ES256 JWT issued by our authorization server, with
// audience bound to the MCP resource URI (RFC 8707). Scope enforcement is
// per-tool (mcp package); this middleware does authentication + audience
// binding.
//
// On failure it responds 401 with a WWW-Authenticate header pointing at the
// Protected Resource Metadata — the discovery hook that sends conformant
// clients into the OAuth flow (MCP spec §Authorization).
func MCPAuth(keys *auth.KeySet, issuer, audience, prmURL string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			challenge := `Bearer realm="mcp", resource_metadata="` + prmURL + `"`

			h := r.Header.Get("Authorization")
			if !strings.HasPrefix(h, "Bearer ") {
				w.Header().Set("WWW-Authenticate", challenge)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			token := strings.TrimPrefix(h, "Bearer ")

			claims, err := auth.ParseMCPAccessToken(keys, token, issuer, audience, time.Now())
			if err != nil {
				w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			ctx := auth.ContextWithAccessTokenClaims(r.Context(), claims)
			ctx = auth.ContextWithUserID(ctx, claims.Subject)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

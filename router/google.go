package router

// The HTTP side of "Sign in with Google" (core/google.SignIn). The web app
// starts a sign-in (start) and sends the browser to the authorization URL;
// Google sends the browser back to the callback, which is the configured
// redirect URI of the OAuth client. The callback is public: it doubles as
// the first sign-in, so the browser need not hold a Courier session — when
// it does, it must belong to the user who started the sign-in.

import (
	"errors"
	"net/http"

	"github.com/geekgonecrazy/courier/core/google"
)

type googleRoutes struct{ signin *google.SignIn }

// start begins a sign-in for the signed-in user and returns the Google
// authorization URL to send the browser to.
func (g *googleRoutes) start(w http.ResponseWriter, r *http.Request) {
	uid, ok := userIDFromCtx(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	authURL, err := g.signin.Start(r.Context(), uid)
	if err != nil {
		writeJSON(w, googleErrorStatus(err), map[string]string{"error": googleErrorReason(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": authURL})
}

// callback is where Google sends the browser back, with the state and (on
// success) the authorization code, or with an error when the person
// declined. Whatever the outcome, the browser is sent to the app, which
// reads the fixed reason from the google query parameter.
func (g *googleRoutes) callback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if r.URL.Query().Get("error") != "" {
		// Declined at Google: drop the pending sign-in so the state
		// cannot be used.
		g.signin.Discard(r.Context(), state)
		redirectGoogle(w, r, "declined")
		return
	}
	uid, _ := userIDFromCtx(r.Context()) // 0: no Courier session yet
	if err := g.signin.Complete(r.Context(), state, r.URL.Query().Get("code"), uid); err != nil {
		redirectGoogle(w, r, googleErrorReason(err))
		return
	}
	redirectGoogle(w, r, "connected")
}

func redirectGoogle(w http.ResponseWriter, r *http.Request, reason string) {
	// The accounts page shows the outcome and is where the sign-in started.
	http.Redirect(w, r, "/accounts?google="+reason, http.StatusFound)
}

// googleErrorReason turns a sign-in error into one of the fixed reasons the
// web app can show; nothing from Google's responses is repeated.
func googleErrorReason(err error) string {
	switch {
	case err == nil:
		return "connected"
	case errors.Is(err, google.ErrNotConfigured):
		return "not_configured"
	case errors.Is(err, google.ErrStateInvalid):
		return "expired"
	case errors.Is(err, google.ErrWrongUser):
		return "wrong_user"
	case errors.Is(err, google.ErrExchangeFailed):
		return "exchange_failed"
	case errors.Is(err, google.ErrNoRefreshToken):
		return "no_offline_access"
	case errors.Is(err, google.ErrNoEmail):
		return "no_email"
	default:
		return "error"
	}
}

func googleErrorStatus(err error) int {
	if errors.Is(err, google.ErrNotConfigured) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

package google

// Tests of the Google token source and sign-in flow against a fake Google
// (an httptest server). Every credential here is synthetic.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/store"
	"github.com/geekgonecrazy/courier/store/sqlite"
)

const (
	testClientID     = "test-client.apps.googleusercontent.com"
	testClientSecret = "test-client-secret"
	testRedirectURI  = "http://127.0.0.1:8080/v1/google/callback"
	testKeyMaterial  = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
)

// fakeGoogle is Google's token and userinfo endpoints, scripted by the test.
type fakeGoogle struct {
	srv *httptest.Server

	mu            sync.Mutex
	codes         map[string]string // authorization code → account email
	tokenCalls    []url.Values      // every token request, as received
	clientAuthOK  []bool            // per token request: authenticated as the OAuth client
	accessTTL     int               // expires_in of issued access tokens
	failExchange  bool              // authorization_code grants fail
	noRefresh     bool              // authorization_code grants return no refresh token
	revoke        bool              // refresh_token grants answer invalid_grant
	noIDToken     bool              // leave the ID token out of the token response
	idTokenAud    string            // aud of the ID token
	userinfoEmail string
}

func startFakeGoogle(t *testing.T) (*fakeGoogle, Endpoints) {
	t.Helper()
	f := &fakeGoogle{codes: map[string]string{}, accessTTL: 3600, idTokenAud: testClientID, userinfoEmail: "fallback@example.com"}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, Endpoints{AuthURL: srv.URL + "/auth", TokenURL: srv.URL + "/token", UserInfoURL: srv.URL + "/userinfo"}
}

func (f *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/token":
		form := url.Values{}
		for k, vs := range r.Form {
			if k == "client_secret" {
				continue // the secret travels, but has no place in a record
			}
			for _, v := range vs {
				form.Add(k, v)
			}
		}
		f.tokenCalls = append(f.tokenCalls, form)
		// The client authenticates either as basic auth or in the form
		// (golang.org/x/oauth2 tries the header first).
		user, pass, hasBasic := r.BasicAuth()
		f.clientAuthOK = append(f.clientAuthOK, (hasBasic && user == testClientID && pass == testClientSecret) ||
			(r.Form.Get("client_id") == testClientID && r.Form.Get("client_secret") == testClientSecret))
		switch form.Get("grant_type") {
		case "authorization_code":
			if f.failExchange {
				tokenError(w, http.StatusBadRequest, "invalid_grant", "Malformed auth code.")
				return
			}
			email, ok := f.codes[form.Get("code")]
			if !ok {
				tokenError(w, http.StatusBadRequest, "invalid_grant", "Unknown code")
				return
			}
			delete(f.codes, form.Get("code")) // single use, like Google's
			body := map[string]any{
				"access_token": "access-" + email, "token_type": "Bearer", "expires_in": f.accessTTL,
			}
			if !f.noRefresh {
				body["refresh_token"] = "refresh-" + email
			}
			if !f.noIDToken {
				body["id_token"] = idToken(email, f.idTokenAud) // names the account of the code
			}
			writeJSON(w, body)
		case "refresh_token":
			if f.revoke {
				tokenError(w, http.StatusBadRequest, "invalid_grant", "Token has been expired or revoked.")
				return
			}
			writeJSON(w, map[string]any{
				"access_token": "access-from-" + form.Get("refresh_token"), "token_type": "Bearer", "expires_in": f.accessTTL,
			})
		default:
			tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "")
		}
	case "/userinfo":
		writeJSON(w, map[string]any{"email": f.userinfoEmail, "email_verified": true})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGoogle) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tokenCalls)
}

// clientAuthenticated reports whether every token request so far carried the
// OAuth client's credentials.
func (f *fakeGoogle) clientAuthenticated() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	ok := len(f.clientAuthOK) > 0
	for _, v := range f.clientAuthOK {
		ok = ok && v
	}
	return ok
}

func tokenError(w http.ResponseWriter, status int, code, desc string) {
	writeJSONStatus(w, status, map[string]string{"error": code, "error_description": desc})
}

func writeJSON(w http.ResponseWriter, body any) { writeJSONStatus(w, http.StatusOK, body) }

func writeJSONStatus(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// idToken mints an unsigned ID token shaped like Google's, valid for
// decades (the tests use a made-up clock).
func idToken(email, aud string) string {
	return mintIDToken("https://accounts.google.com", aud, time.Unix(4_000_000_000, 0), email, true)
}

func mintIDToken(iss, aud string, exp time.Time, email string, verified bool) string {
	enc := base64.RawURLEncoding
	payload := fmt.Sprintf(`{"iss":%q,"aud":%q,"exp":%d,"email":%q,"email_verified":%v,"name":"Test"}`,
		iss, aud, exp.Unix(), email, verified)
	return enc.EncodeToString([]byte(`{"alg":"RS256","kid":"key"}`)) + "." + enc.EncodeToString([]byte(payload)) + ".c2lnbmF0dXJl"
}

// signIn wires a SignIn with a real store against the fake Google. The
// returned clock can be moved to expire a pending sign-in.
func newSignIn(t *testing.T) (*SignIn, *sqlite.Store, *store.User, *fakeGoogle, *time.Time) {
	t.Helper()
	fake, ep := startFakeGoogle(t)
	st, err := sqlite.Open(t.TempDir() + "/google.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	u, err := st.Users().Create(context.Background(), "user@example.com", "hash", "")
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(testKeyMaterial)
	if err != nil {
		t.Fatal(err)
	}
	cred := Credentials{ClientID: testClientID, ClientSecret: testClientSecret, RedirectURI: testRedirectURI}
	now := time.Unix(1_800_000_000, 0).UTC()
	s := &SignIn{
		Store: st, Secrets: box, Tokens: NewTokens(cred, ep, box, nil),
		Credentials: cred, Endpoints: ep, Now: func() time.Time { return now },
	}
	return s, st, u, fake, &now
}

// begin starts a sign-in and returns its state and the authorization URL.
func begin(t *testing.T, s *SignIn, userID int64) (string, *url.URL) {
	t.Helper()
	authURL, err := s.Start(context.Background(), userID)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("authorization URL %q: %v", authURL, err)
	}
	return u.Query().Get("state"), u
}

// approve stands in for the person approving the sign-in at Google: the
// authorization code Google would send back for the account.
func (f *fakeGoogle) approve(state, email string) string {
	code := "code-for-" + email
	f.mu.Lock()
	f.codes[code] = email
	f.mu.Unlock()
	return code
}

// --- token source ---

func TestTokensRefreshCachingAndRevocation(t *testing.T) {
	fake, ep := startFakeGoogle(t)
	box, err := secret.New(testKeyMaterial)
	if err != nil {
		t.Fatal(err)
	}
	tokens := NewTokens(Credentials{ClientID: testClientID, ClientSecret: testClientSecret}, ep, box, nil)
	enc, err := box.Encrypt([]byte("refresh-token-1"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Tokens that expire on arrival (the library refreshes shortly before a
	// token expires): every call refreshes, with the refresh token and the
	// client credentials.
	fake.mu.Lock()
	fake.accessTTL = 1
	fake.mu.Unlock()
	tok, err := tokens.AccessToken(ctx, enc)
	if err != nil || tok != "access-from-refresh-token-1" {
		t.Fatalf("AccessToken = %q, %v", tok, err)
	}
	if _, err := tokens.AccessToken(ctx, enc); err != nil || fake.calls() != 2 {
		t.Fatalf("an expired access token was not refreshed: %v, %d token requests", err, fake.calls())
	}
	call := fake.tokenCalls[0]
	if call.Get("grant_type") != "refresh_token" || call.Get("refresh_token") != "refresh-token-1" {
		t.Fatalf("refresh request = %v", call)
	}
	if !fake.clientAuthenticated() {
		t.Fatal("the refresh request did not authenticate the OAuth client")
	}
	if _, ok := call["client_secret"]; ok {
		t.Fatal("client_secret recorded")
	}

	// invalid_grant means the refresh token was revoked: the caller gets a
	// clear error, and it sticks without asking Google again.
	fake.mu.Lock()
	fake.revoke = true
	fake.mu.Unlock()
	if _, err := tokens.AccessToken(ctx, enc); err != ErrRevoked {
		t.Fatalf("AccessToken after revocation = %v, want ErrRevoked", err)
	}
	calls := fake.calls()
	if _, err := tokens.AccessToken(ctx, enc); err != ErrRevoked || fake.calls() != calls {
		t.Fatalf("revocation retried Google: err = %v, requests %d → %d", err, calls, fake.calls())
	}

	// A new sign-in stores a new ciphertext, which starts over: the token
	// is fetched again, then cached while it lives (so later calls are free).
	fake.mu.Lock()
	fake.revoke, fake.accessTTL = false, 3600
	fake.mu.Unlock()
	enc2, err := box.Encrypt([]byte("refresh-token-2"))
	if err != nil {
		t.Fatal(err)
	}
	calls = fake.calls()
	tok, err = tokens.AccessToken(ctx, enc2)
	if err != nil || tok != "access-from-refresh-token-2" || fake.calls() != calls+1 {
		t.Fatalf("AccessToken with a new token = %q, %v, %d → %d token requests", tok, err, calls, fake.calls())
	}
	if again, _ := tokens.AccessToken(ctx, enc2); again != tok || fake.calls() != calls+1 {
		t.Fatalf("a valid access token was not cached: %d → %d token requests", calls, fake.calls())
	}
	tokens.Forget(enc2)
	if _, err := tokens.AccessToken(ctx, enc2); err != nil || fake.calls() != calls+2 {
		t.Fatalf("Forget did not drop the cached token: %v, %d → %d token requests", err, calls, fake.calls())
	}

	// Undecryptable ciphertext is an error, not a panic or a Google call.
	if _, err := tokens.AccessToken(ctx, "not-ciphertext"); err == nil {
		t.Fatal("AccessToken with bad ciphertext succeeded")
	}
	if fake.calls() != calls+2 {
		t.Fatal("a bad ciphertext reached the token endpoint")
	}
}

// --- sign-in flow ---

// Sign-ins arrive as concurrent HTTP requests and share one SignIn; with no
// logger, client or clock wired in, the defaults must not be written into it.
func TestSignInConcurrent(t *testing.T) {
	s, st, u, fake, _ := newSignIn(t)
	s.Logger, s.Client, s.Now = nil, nil, nil
	const n = 6
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			email := fmt.Sprintf("person-%d@example.com", i)
			state, _ := begin(t, s, u.ID)
			if err := s.Complete(context.Background(), state, fake.approve(state, email), u.ID); err != nil {
				t.Errorf("sign-in %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if mails, _ := st.MailAccounts().List(context.Background(), u.ID); len(mails) != n {
		t.Fatalf("%d mail accounts after %d sign-ins", len(mails), n)
	}
	if cals, _ := st.CalendarAccounts().List(context.Background(), u.ID); len(cals) != n {
		t.Fatalf("%d calendar accounts after %d sign-ins", len(cals), n)
	}
}

func TestSignInStartBuildsTheAuthorizationRequest(t *testing.T) {
	s, st, u, _, _ := newSignIn(t)
	state, authURL := begin(t, s, u.ID)
	q := authURL.Query()

	if q.Get("client_id") != testClientID || q.Get("redirect_uri") != testRedirectURI {
		t.Fatalf("client/redirect = %q / %q", q.Get("client_id"), q.Get("redirect_uri"))
	}
	if got := q.Get("scope"); got != strings.Join(Scopes, " ") || strings.Contains(got, "  ") {
		t.Fatalf("scope = %q", got)
	}
	for _, want := range [][2]string{
		{"response_type", "code"}, {"access_type", "offline"}, {"prompt", "consent"}, {"code_challenge_method", "S256"},
	} {
		if q.Get(want[0]) != want[1] {
			t.Errorf("%s = %q, want %q", want[0], q.Get(want[0]), want[1])
		}
	}
	if len(state) < 40 || q.Get("code_challenge") == "" {
		t.Fatalf("state = %q, challenge = %q", state, q.Get("code_challenge"))
	}
	if authURL.Path != "/auth" {
		t.Fatalf("authorization URL host = %s", authURL)
	}

	// The state is stored hashed, bound to the user, with the verifier that
	// matches the challenge and a ten-minute lifetime.
	pending, err := st.Google().ConsumeSignIn(context.Background(), HashState(state), s.Now())
	if err != nil {
		t.Fatal(err)
	}
	if pending.UserID != u.ID || pending.RedirectURI != testRedirectURI {
		t.Fatalf("pending sign-in = %+v", pending)
	}
	if pending.ExpiresAt.Sub(pending.CreatedAt) != 10*time.Minute {
		t.Fatalf("pending sign-in lives %v", pending.ExpiresAt.Sub(pending.CreatedAt))
	}
	if want := oauth2.S256ChallengeFromVerifier(pending.Verifier); want != q.Get("code_challenge") {
		t.Fatal("the stored verifier does not match the code challenge sent to Google")
	}

	// Nothing is stored in the clear: the state itself is not in the database.
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM google_signins WHERE state_hash = ? OR verifier = ?`, state, state).Scan(&n); err != nil || n != 0 {
		t.Fatalf("state stored in the clear: n = %d, %v", n, err)
	}
}

func TestSignInCompleteCreatesTheAccountPair(t *testing.T) {
	s, st, u, fake, _ := newSignIn(t)
	email := "Person@Example.com"
	fake.mu.Lock()
	fake.mu.Unlock()
	var gotMail, gotCal int64
	s.OnConnect = func(mailID, calID int64) { gotMail, gotCal = mailID, calID }

	state, _ := begin(t, s, u.ID)
	if err := s.Complete(context.Background(), state, fake.approve(state, email), 0); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	// The token exchange presented the code, the verifier, the same
	// redirect URI and the client credentials.
	exchange := fake.tokenCalls[0]
	if exchange.Get("grant_type") != "authorization_code" || exchange.Get("code") != "code-for-"+email ||
		exchange.Get("redirect_uri") != testRedirectURI || len(exchange.Get("code_verifier")) < 40 {
		t.Fatalf("exchange request = %v", exchange)
	}
	if !fake.clientAuthenticated() {
		t.Fatal("the exchange did not authenticate the OAuth client")
	}

	// One mail account and one calendar account, linked, signed in as the
	// Google account (its address, lower-cased).
	mails, _ := st.MailAccounts().List(context.Background(), u.ID)
	cals, _ := st.CalendarAccounts().List(context.Background(), u.ID)
	if len(mails) != 1 || len(cals) != 1 {
		t.Fatalf("accounts = %d mail, %d calendar; want 1 and 1", len(mails), len(cals))
	}
	mail, cal := mails[0], cals[0]
	link := store.GoogleLink(u.ID, email)
	if mail.AuthType != store.AuthTypeGoogle || mail.Email != "person@example.com" || mail.GoogleLink != link ||
		mail.Host != GmailIMAPHost || mail.Port != 993 || mail.Username != "person@example.com" {
		t.Fatalf("mail account = %+v", mail)
	}
	if cal.AuthType != store.AuthTypeGoogle || cal.GoogleLink != link || cal.URL != CalDAVURL {
		t.Fatalf("calendar account = %+v", cal)
	}
	if gotMail != mail.ID || gotCal != cal.ID {
		t.Fatalf("OnConnect = %d, %d; want %d, %d", gotMail, gotCal, mail.ID, cal.ID)
	}

	// The refresh token is stored encrypted on both rows and decrypts back.
	plain, err := s.Secrets.Decrypt(mail.PasswordEnc)
	if err != nil || string(plain) != "refresh-"+email {
		t.Fatalf("stored token = %q, %v", plain, err)
	}
	if cal.PasswordEnc != mail.PasswordEnc {
		t.Fatal("the two halves do not share the token")
	}
	var stored string
	if err := st.DB().QueryRow(`SELECT group_concat(password_enc) FROM (SELECT password_enc FROM mail_accounts UNION ALL SELECT password_enc FROM calendar_accounts)`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "refresh-") {
		t.Fatal("the refresh token is stored in the clear")
	}
	// And the token source can already use it.
	if tok, err := s.Tokens.AccessToken(context.Background(), mail.PasswordEnc); err != nil || tok != "access-from-refresh-"+email {
		t.Fatalf("AccessToken = %q, %v", tok, err)
	}

	// Signing in again with the same Google account updates the pair.
	fake.mu.Lock()
	fake.mu.Unlock()
	state, _ = begin(t, s, u.ID)
	if err := s.Complete(context.Background(), state, fake.approve(state, email), u.ID); err != nil {
		t.Fatalf("Complete again: %v", err)
	}
	if mails, _ = st.MailAccounts().List(context.Background(), u.ID); len(mails) != 1 || mails[0].ID != mail.ID {
		t.Fatalf("second sign-in = %+v, want the same row", mails)
	}
}

func TestSignInRejectsBadStates(t *testing.T) {
	s, st, u, fake, now := newSignIn(t)
	email := "person@example.com"
	fake.mu.Lock()
	fake.mu.Unlock()
	ctx := context.Background()
	other, err := st.Users().Create(ctx, "other@example.com", "hash", "")
	if err != nil {
		t.Fatal(err)
	}

	// A state nobody started, a tampered one, and a missing code.
	for _, state := range []string{"", "not-a-state"} {
		if err := s.Complete(ctx, state, "code", u.ID); err != ErrStateInvalid {
			t.Errorf("Complete(%q) = %v, want ErrStateInvalid", state, err)
		}
	}
	state, _ := begin(t, s, u.ID)
	if err := s.Complete(ctx, state+"x", fake.approve(state, email), u.ID); err != ErrStateInvalid {
		t.Fatalf("tampered state = %v", err)
	}
	if err := s.Complete(ctx, state, "", u.ID); err != ErrStateInvalid {
		t.Fatalf("missing code = %v", err)
	}

	// Expired: the sign-in took longer than ten minutes.
	state, _ = begin(t, s, u.ID)
	*now = now.Add(11 * time.Minute)
	if err := s.Complete(ctx, state, fake.approve(state, email), u.ID); err != ErrStateInvalid {
		t.Fatalf("expired state = %v", err)
	}

	// Wrong user: the browser is signed in to Courier as someone else. The
	// state is used up by the attempt.
	state, _ = begin(t, s, u.ID)
	if err := s.Complete(ctx, state, fake.approve(state, email), other.ID); err != ErrWrongUser {
		t.Fatalf("wrong user = %v, err", err)
	}
	if err := s.Complete(ctx, state, fake.approve(state, email), u.ID); err != ErrStateInvalid {
		t.Fatalf("state after a rejected attempt = %v, want ErrStateInvalid", err)
	}

	// Reuse: a sign-in completes once.
	state, _ = begin(t, s, u.ID)
	if err := s.Complete(ctx, state, fake.approve(state, email), u.ID); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if err := s.Complete(ctx, state, fake.approve(state, email), u.ID); err != ErrStateInvalid {
		t.Fatalf("reused state = %v, want ErrStateInvalid", err)
	}
	if n := len(fake.codes); n != 1 {
		t.Fatalf("the reused state reached Google's token endpoint: %d codes left", n)
	}

	if mails, _ := st.MailAccounts().List(ctx, u.ID); len(mails) != 1 {
		t.Fatalf("rejected sign-ins created accounts: %+v", mails)
	}
}

func TestSignInFailuresAfterTheState(t *testing.T) {
	ctx := context.Background()

	// The code exchange fails (expired code, Google unavailable...).
	s, st, u, fake, _ := newSignIn(t)
	fake.mu.Lock()
	fake.failExchange = true
	fake.mu.Unlock()
	state, _ := begin(t, s, u.ID)
	err := s.Complete(ctx, state, fake.approve(state, "person@example.com"), u.ID)
	if err != ErrExchangeFailed {
		t.Fatalf("failed exchange = %v", err)
	}
	if mails, _ := st.MailAccounts().List(ctx, u.ID); len(mails) != 0 {
		t.Fatalf("a failed exchange created accounts: %+v", mails)
	}

	// No refresh token: Courier could not keep syncing, so nothing is stored.
	s, st, u, fake, _ = newSignIn(t)
	fake.mu.Lock()
	fake.noRefresh = true
	fake.mu.Unlock()
	state, _ = begin(t, s, u.ID)
	if err := s.Complete(ctx, state, fake.approve(state, "person@example.com"), u.ID); err != ErrNoRefreshToken {
		t.Fatalf("no refresh token = %v", err)
	}
	if cals, _ := st.CalendarAccounts().List(ctx, u.ID); len(cals) != 0 {
		t.Fatalf("a sign-in without offline access created accounts: %+v", cals)
	}

	// Without a client nothing can be started or completed.
	s, _, u, _, _ = newSignIn(t)
	s.Credentials.ClientID = ""
	if _, err := s.Start(ctx, u.ID); err != ErrNotConfigured {
		t.Fatalf("Start unconfigured = %v", err)
	}
	if err := s.Complete(ctx, "state", "code", 0); err != ErrNotConfigured {
		t.Fatalf("Complete unconfigured = %v", err)
	}
}

func TestSignInFindsTheEmail(t *testing.T) {
	ctx := context.Background()
	email := "person@example.com"

	// The email comes from the ID token...
	s, st, u, fake, _ := newSignIn(t)
	fake.mu.Lock()
	fake.userinfoEmail = "nobody@example.com" // would be used only without an ID token
	fake.mu.Unlock()
	state, _ := begin(t, s, u.ID)
	if err := s.Complete(ctx, state, fake.approve(state, email), 0); err != nil {
		t.Fatal(err)
	}
	if mails, _ := st.MailAccounts().List(ctx, u.ID); len(mails) != 1 || mails[0].Email != email {
		t.Fatalf("accounts = %+v, want the ID token's address", mails)
	}

	// ...or, when the ID token has none (or was issued to another client),
	// from the userinfo endpoint.
	for name, idTok := range map[string]struct {
		absent bool
		aud    string
	}{"no ID token": {true, testClientID}, "other audience": {false, "someone-elses-client"}} {
		s, st, u, fake, _ := newSignIn(t)
		fake.mu.Lock()
		fake.noIDToken, fake.idTokenAud, fake.userinfoEmail = idTok.absent, idTok.aud, email
		fake.mu.Unlock()
		state, _ := begin(t, s, u.ID)
		if err := s.Complete(ctx, state, fake.approve(state, email), 0); err != nil {
			t.Fatalf("%s: Complete: %v", name, err)
		}
		if mails, _ := st.MailAccounts().List(ctx, u.ID); len(mails) != 1 || mails[0].Email != email {
			t.Fatalf("%s: accounts = %+v, want the userinfo address", name, mails)
		}
	}

	// No address from either source: the sign-in fails with a safe error.
	s, st, u, fake, _ = newSignIn(t)
	fake.mu.Lock()
	fake.noIDToken, fake.userinfoEmail = true, ""
	fake.mu.Unlock()
	state, _ = begin(t, s, u.ID)
	if err := s.Complete(ctx, state, fake.approve(state, email), 0); err != ErrNoEmail {
		t.Fatalf("no email = %v", err)
	}
	if mails, _ := st.MailAccounts().List(ctx, u.ID); len(mails) != 0 {
		t.Fatalf("accounts without an address: %+v", mails)
	}

	// An ID token that is expired, issued by someone else, or whose address
	// is not verified is not trusted, even though it carries an address.
	now := time.Now()
	for name, tok := range map[string]string{
		"expired":        mintIDToken("https://accounts.google.com", testClientID, now.Add(-time.Minute), email, true),
		"unverified":     mintIDToken("https://accounts.google.com", testClientID, now.Add(time.Hour), email, false),
		"foreign issuer": mintIDToken("https://evil.example.com", testClientID, now.Add(time.Hour), email, true),
		"no address":     mintIDToken("https://accounts.google.com", testClientID, now.Add(time.Hour), "", true),
		"garbage":        "not.a.jwt",
	} {
		if got, err := emailFromIDToken(tok, testClientID, now); err == nil || got != "" {
			t.Errorf("%s ID token was accepted: %q, %v", name, got, err)
		}
	}
	// The other issuer spelling Google uses is accepted.
	if got, err := emailFromIDToken(mintIDToken("accounts.google.com", testClientID, now.Add(time.Hour), email, true), testClientID, now); err != nil || got != email {
		t.Fatalf("accounts.google.com issuer = %q, %v", got, err)
	}
}

// TestSafeTokenError makes sure an error that reaches a log or an API does
// not repeat Google's response body.
func TestSafeTokenError(t *testing.T) {
	res := &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"}
	err := error(&oauth2.RetrieveError{Response: res, Body: []byte(`{"error":"invalid_grant","error_description":"revoked","secret":"do-not-print"}`),
		ErrorCode: "invalid_grant", ErrorDescription: "revoked"})
	if got := safeTokenError(err).Error(); strings.Contains(got, "do-not-print") || !strings.Contains(got, "invalid_grant") {
		t.Fatalf("safeTokenError = %q", got)
	}
	if !IsRevoked(err) {
		t.Fatal("invalid_grant not recognised as a revocation")
	}
	if IsRevoked(error(&oauth2.RetrieveError{Response: res, ErrorCode: "invalid_client"})) {
		t.Fatal("invalid_client taken for a revocation")
	}
	if !strings.Contains(safeTokenError(error(&oauth2.RetrieveError{Response: res, Body: []byte("do-not-print")})).Error(), "400 Bad Request") {
		t.Fatal("a bodyless error code lost its status")
	}
}

package router

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/geekgonecrazy/courier/config"
	"github.com/geekgonecrazy/courier/controllers"
	"github.com/geekgonecrazy/courier/core/auth"
	"github.com/geekgonecrazy/courier/core/calsync"
	"github.com/geekgonecrazy/courier/core/mailsync"
	"github.com/geekgonecrazy/courier/core/secret"
	"github.com/geekgonecrazy/courier/store/sqlite"
)

func ctxBackground() context.Context { return context.Background() }

func mustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestOAuthMCPFlow exercises the complete integration:
//
//	unauthenticated /mcp → 401 discovery hook → DCR → authorize (session
//	cookie auto-approve) → token exchange (PKCE) → stateless MCP tools/call
//	→ refresh rotation → reuse detection → revocation from the management API.
func TestOAuthMCPFlow(t *testing.T) {
	cfg := config.Config{
		Server:   config.ServerConfig{Address: config.AddressList{":0"}, PublicURL: "https://log.test"},
		Database: config.DatabaseConfig{Path: "unused"},
		Auth: config.AuthConfig{
			AccessTokenTTL:  15 * time.Minute,
			RefreshTokenTTL: 720 * time.Hour,
			CookieSecure:    true,
		},
		MCP: config.MCPConfig{Enabled: true, AccessTokenTTL: 15 * time.Minute, CodeTTL: 5 * time.Second},
	}

	st, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// The single user (registration is closed).
	if _, err := st.Users().Create(ctxBackground(), "ana@example.com", mustHash(t, "correct-horse-battery"), "Ana"); err != nil {
		t.Fatal(err)
	}

	keys, err := auth.GenerateKeySet()
	if err != nil {
		t.Fatal(err)
	}
	cookieOpts := controllers.CookieOptions{Secure: true}
	authCtrl := controllers.NewAuthController(st, keys, Issuer(cfg.Server.PublicURL), cfg.Auth, cookieOpts)
	box, err := secret.New("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	mailCtrl := controllers.NewMailController(st, mailsync.NewEngine(st, box, mailsync.Config{}, discardLogger()), nil, cfg.Mail)
	calendarCtrl := controllers.NewCalendarController(st, calsync.NewEngine(st, box, discardLogger()), nil)

	handler, err := New(ctxBackground(), Deps{
		Cfg: cfg, Logger: discardLogger(), Keys: keys, Auth: authCtrl, Mail: mailCtrl, Calendar: calendarCtrl,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// Browser session behaves like a real one: login sets cookies, later
	// requests (authorize endpoint) present them.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	baseURL, _ := url.Parse(srv.URL)
	jar.SetCookies(baseURL, nil)
	client.Jar = jar

	// --- login (browser session) ---
	cookies := login(t, client, srv.URL, "ana@example.com", "correct-horse-battery")

	// --- discovery: unauthenticated /mcp hands clients the OAuth entry point ---
	res, err := client.Post(srv.URL+"/mcp", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mcp: status = %d, want 401", res.StatusCode)
	}
	wwwAuth := res.Header.Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, "resource_metadata=\"https://log.test/.well-known/oauth-protected-resource\"") {
		t.Fatalf("WWW-Authenticate missing resource_metadata: %q", wwwAuth)
	}

	// --- PRM + AS metadata + JWKS ---
	prm := getJSON(t, client, srv.URL+"/.well-known/oauth-protected-resource")
	if prm["resource"] != "https://log.test/mcp" {
		t.Fatalf("PRM resource = %v", prm["resource"])
	}
	if asm := getJSON(t, client, srv.URL+"/.well-known/oauth-authorization-server"); asm["issuer"] != "https://log.test" {
		t.Fatalf("AS metadata issuer = %v", asm["issuer"])
	}
	if jwks := getJSON(t, client, srv.URL+"/.well-known/jwks.json"); len(jwks["keys"].([]any)) != 1 {
		t.Fatalf("JWKS keys = %v", jwks["keys"])
	}

	// --- DCR ---
	regBody := `{"client_name":"Claude","redirect_uris":["http://localhost:5173/callback"]}`
	res, err = client.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(regBody))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	if err := json.NewDecoder(res.Body).Decode(&reg); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("DCR: status = %d body = %v", res.StatusCode, reg)
	}
	clientID := reg["client_id"].(string)

	// --- authorize → consent → code ---
	verifier := pkceVerifier(t)
	challenge := pkceS256(t, verifier)
	authorizeQuery := fmt.Sprintf("response_type=code&client_id=%s&redirect_uri=%s&scope=read%%20write&code_challenge=%s&code_challenge_method=S256&resource=https://log.test/mcp&state=xyz",
		url.QueryEscape(clientID), url.QueryEscape("http://localhost:5173/callback"), challenge)

	// GET authorize must never issue a code directly — it hands off to the
	// consent screen.
	codeRes, err := client.Get(srv.URL + "/oauth/authorize?" + authorizeQuery)
	if err != nil {
		t.Fatal(err)
	}
	codeRes.Body.Close()
	if codeRes.StatusCode != http.StatusFound {
		t.Fatalf("authorize: status = %d, want 302", codeRes.StatusCode)
	}
	if next := codeRes.Header.Get("Location"); !strings.HasPrefix(next, "/connect?next=") {
		t.Fatalf("authorize redirect = %q, want /connect?next=…", next)
	}

	// Consent approval (the form's submit target) issues the code.
	consentRes := consentPost(t, client, srv.URL, authorizeQuery, true)
	if consentRes["redirect"] == "" {
		t.Fatalf("consent response missing redirect: %v", consentRes)
	}
	code, state := redirectParams(t, consentRes["redirect"])
	if code == "" || state != "xyz" {
		t.Fatalf("redirect params: code=%q state=%q", code, state)
	}

	// Decline must redirect with error=access_denied, not issue a code.
	declined := consentPost(t, client, srv.URL, authorizeQuery, false)
	if !strings.Contains(declined["redirect"], "error=access_denied") {
		t.Fatalf("decline redirect = %v", declined["redirect"])
	}
	if strings.Contains(declined["redirect"], "code=") && !strings.Contains(declined["redirect"], "error=") {
		t.Fatal("decline issued a code")
	}

	// --- token exchange (PKCE) ---
	access, refresh := tokenRequest(t, client, srv.URL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"client_id":     {clientID},
		"redirect_uri":  {"http://localhost:5173/callback"},
	})

	// --- stateless MCP: initialize → tools/list → tools/call ---
	callMCP := func(method string, params string, expectStatus int) map[string]any {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
		req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+access)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != expectStatus {
			b := new(bytes.Buffer)
			_, _ = b.ReadFrom(res.Body)
			t.Fatalf("MCP %s: status = %d, want %d, body = %s", method, res.StatusCode, expectStatus, b.String())
		}
		if expectStatus != http.StatusOK {
			return nil
		}
		var out map[string]any
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	init := callMCP("initialize", `{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"0"}}`, http.StatusOK)
	if init["result"] == nil {
		t.Fatalf("initialize result missing: %v", init)
	}
	tools := callMCP("tools/list", `{}`, http.StatusOK)
	toolList := tools["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, tool := range toolList {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	if len(toolList) != 20 {
		t.Fatalf("expected 20 tools, got %d: %v", len(toolList), names)
	}
	for _, name := range []string{"list_mail_messages", "get_mail_message", "move_mail_message", "move_mail_messages", "create_mail_folder", "mark_mail_message_unread", "list_mail_unsubscribes", "list_calendar_events"} {
		if !names[name] {
			t.Errorf("tool %q missing from tools/list", name)
		}
	}
	// Sending mail is a web-UI-only feature: it must not be reachable by
	// agents over MCP.
	if names["send_mail"] {
		t.Error("tool \"send_mail\" must not be exposed over MCP")
	}
	if names["unsubscribe_mail_message"] {
		t.Error("tool \"unsubscribe_mail_message\" must not be exposed over MCP")
	}
	// Nothing that handles account passwords is reachable over MCP.
	for _, name := range []string{"create_mail_account", "update_mail_account", "delete_mail_account"} {
		if names[name] {
			t.Errorf("tool %q must not be exposed over MCP", name)
		}
	}

	// Write tool rejected on a read-only token: exchange a second authorize
	// (scope=read) for tokens, then attempt mark_mail_message_read — expect a
	// tool error.
	verifier2 := pkceVerifier(t)
	authorizeQuery2 := fmt.Sprintf("response_type=code&client_id=%s&redirect_uri=%s&scope=read&code_challenge=%s&code_challenge_method=S256&resource=https://log.test/mcp",
		url.QueryEscape(clientID), url.QueryEscape("http://localhost:5173/callback"), pkceS256(t, verifier2))
	roConsent := consentPost(t, client, srv.URL, authorizeQuery2, true)
	code2, _ := redirectParams(t, roConsent["redirect"])
	accessRO, _ := tokenRequest(t, client, srv.URL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code2},
		"code_verifier": {verifier2},
		"client_id":     {clientID},
		"redirect_uri":  {"http://localhost:5173/callback"},
	})

	roReq, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mark_mail_message_read","arguments":{"id":1}}}`))
	roReq.Header.Set("Content-Type", "application/json")
	roReq.Header.Set("Accept", "application/json, text/event-stream")
	roReq.Header.Set("Authorization", "Bearer "+accessRO)
	roRes, err := client.Do(roReq)
	if err != nil {
		t.Fatal(err)
	}
	var roOut map[string]any
	_ = json.NewDecoder(roRes.Body).Decode(&roOut)
	roRes.Body.Close()
	if roRes.StatusCode != http.StatusOK {
		t.Fatalf("read-only tools/call: status = %d", roRes.StatusCode)
	}
	roResult, _ := roOut["result"].(map[string]any)
	if roResult == nil || roResult["isError"] != true {
		t.Fatalf("expected tool error for write-without-scope, got: %v", roOut)
	}

	// --- refresh rotation ---
	_, refresh2 := tokenRequest(t, client, srv.URL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {clientID},
	})

	// Reusing the rotated-away token must kill the family.
	tokenRequestErr(t, client, srv.URL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh}, // old token, already rotated
		"client_id":     {clientID},
	})
	tokenRequestErr(t, client, srv.URL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh2}, // family revoked by reuse detection
		"client_id":     {clientID},
	})

	// --- management API: list + revoke ---
	listRes := getAuthJSON(t, client, srv.URL+"/v1/auth/connected-apps", cookies)
	apps := listRes["apps"].([]any)
	if len(apps) != 1 {
		t.Fatalf("connected apps = %d, want 1", len(apps))
	}
	if apps[0].(map[string]any)["name"] != "Claude" {
		t.Fatalf("app name = %v", apps[0].(map[string]any)["name"])
	}

	revokeBody := `{"client_id":"` + clientID + `"}`
	req, _ := http.NewRequest("POST", srv.URL+"/v1/auth/connected-apps/"+url.PathEscape(clientID)+":revoke", strings.NewReader(revokeBody))
	req.Header.Set("Cookie", cookies)
	req.Header.Set("Content-Type", "application/json")
	revokeRes, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	revokeRes.Body.Close()
	if revokeRes.StatusCode != http.StatusOK {
		t.Fatalf("revoke: status = %d", revokeRes.StatusCode)
	}

	// --- security invariants ---
	// Browser refresh tokens are useless at the OAuth token endpoint.
	browserRefresh := browserRefreshToken(t, client, cookies)
	tokenRequestErr(t, client, srv.URL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {browserRefresh},
	})
	// Unregistered redirect URI → plain 400, no redirect.
	badRedirect := srv.URL + "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(clientID) + "&redirect_uri=" + url.QueryEscape("https://evil.example/cb")
	if res, err := client.Get(badRedirect); err != nil || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unregistered redirect: status = %v, want 400", statusOf(res, err))
	} else {
		res.Body.Close()
	}
}

// --- helpers ---

func login(t *testing.T, client *http.Client, base, email, password string) string {
	t.Helper()
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	res, err := client.Post(base+"/v1/auth/login", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("login: status = %d", res.StatusCode)
	}
	var access, refresh string
	for _, c := range res.Cookies() {
		switch c.Name {
		case "access_token":
			access = c.Name + "=" + c.Value
		case "refresh_token":
			refresh = c.Name + "=" + c.Value
		}
	}
	if access == "" || refresh == "" {
		t.Fatal("login did not set both cookies")
	}
	return access + "; " + refresh
}

func consentPost(t *testing.T, client *http.Client, base, authorizeQuery string, approve bool) map[string]string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"authorize": authorizeQuery, "approve": approve})
	res, err := client.Post(base+"/oauth/consent", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	// Approve → 200 with the redirect in JSON. Decline → 302 with the
	// access_denied redirect in Location. Both carry the client redirect.
	if res.StatusCode == http.StatusOK {
		var out map[string]string
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if loc := res.Header.Get("Location"); loc != "" && res.StatusCode/100 == 3 {
		return map[string]string{"redirect": loc}
	}
	b := new(bytes.Buffer)
	_, _ = b.ReadFrom(res.Body)
	t.Fatalf("consent: status = %d body = %s", res.StatusCode, b.String())
	return nil
}

func tokenRequest(t *testing.T, client *http.Client, base string, form url.Values) (access, refresh string) {
	t.Helper()
	res, err := client.PostForm(base+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("token request: status = %d, body = %v", res.StatusCode, out)
	}
	access = out["access_token"].(string)
	refresh = out["refresh_token"].(string)
	if access == "" || refresh == "" {
		t.Fatal("token response missing tokens")
	}
	return access, refresh
}

func tokenRequestErr(t *testing.T, client *http.Client, base string, form url.Values) {
	t.Helper()
	res, err := client.PostForm(base+"/oauth/token", form)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected invalid_grant, got status = %d", res.StatusCode)
	}
}

func pkceVerifier(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func pkceS256(t *testing.T, verifier string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func redirectParams(t *testing.T, location string) (code, state string) {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("code"), u.Query().Get("state")
}

func getJSON(t *testing.T, client *http.Client, url string) map[string]any {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d", url, res.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func getAuthJSON(t *testing.T, client *http.Client, url, cookies string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Cookie", cookies)
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d", url, res.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func browserRefreshToken(t *testing.T, client *http.Client, cookies string) string {
	t.Helper()
	var refresh string
	for _, part := range strings.Split(cookies, "; ") {
		if strings.HasPrefix(part, "refresh_token=") {
			refresh = strings.TrimPrefix(part, "refresh_token=")
		}
	}
	if refresh == "" {
		t.Fatal("no browser refresh token in cookies")
	}
	return refresh
}

func statusOf(res *http.Response, err error) any {
	if err != nil {
		return err.Error()
	}
	res.Body.Close()
	return res.StatusCode
}

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// minimal is a valid config with the address line replaced.
func minimal(address string) string {
	return strings.ReplaceAll(`
server:
  address: ADDRESS
  public_url: "https://mail.example.com"
database:
  path: db.db
auth:
  jwt_private_key: "key"
mail:
  encryption_key: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
`, "ADDRESS", address)
}

func load(t *testing.T, body string) (Config, error) {
	t.Helper()
	return Load(writeConfig(t, body))
}

func TestServerAddressForms(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		want    []string
		wantErr string
	}{
		{"single string keeps working", `":8080"`, []string{":8080"}, ""},
		{"unquoted single string", `127.0.0.1:8080`, []string{"127.0.0.1:8080"}, ""},
		{"yaml list", `["192.168.1.10:8080", "127.0.0.1:8080"]`, []string{"192.168.1.10:8080", "127.0.0.1:8080"}, ""},
		{"comma-separated string", `"192.168.1.10:8080, 127.0.0.1:8080"`, []string{"192.168.1.10:8080", "127.0.0.1:8080"}, ""},
		{"list ignores blanks", `["127.0.0.1:8080", ""]`, []string{"127.0.0.1:8080"}, ""},
		{"missing port", `"127.0.0.1"`, nil, "must be host:port"},
		{"empty list", `[]`, nil, "server.address is required"},
		{"not a string", `[8080]`, nil, "must be strings"},
		{"mapping", `{host: localhost}`, nil, "single address or a list"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, err := load(t, minimal(c.yaml))
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() = %v", err)
			}
			if got := []string(cfg.Server.Address); strings.Join(got, "|") != strings.Join(c.want, "|") {
				t.Fatalf("Address = %v, want %v", got, c.want)
			}
		})
	}
}

func TestGoogleConfig(t *testing.T) {
	const google = `
google:
  client_id: "my-client-id.apps.googleusercontent.com"
  client_secret: "%s"
  redirect_uri: "http://127.0.0.1:9090/v1/google/callback"
`
	// Unset: off, with the default redirect URI.
	cfg, err := load(t, minimal(`":8080"`))
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if cfg.Google.Enabled() || cfg.Google.RedirectURI != "http://127.0.0.1:8080/v1/google/callback" {
		t.Fatalf("Google defaults = %+v", cfg.Google)
	}

	// Configured: the secret may come from the environment.
	t.Setenv("GOOGLE_CLIENT_SECRET", "s3cret")
	cfg, err = load(t, minimal(`":8080"`)+strings.Replace(google, "%s", "${GOOGLE_CLIENT_SECRET}", 1))
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if !cfg.Google.Enabled() || cfg.Google.ClientSecret != "s3cret" {
		t.Fatalf("Google = %+v", cfg.Google)
	}
	if got, err := cfg.Google.LoopbackURL(); err != nil || got != "http://127.0.0.1:9090" {
		t.Fatalf("LoopbackURL() = %q, %v", got, err)
	}

	// A client id without a secret is a configuration error.
	if _, err := load(t, minimal(`":8080"`)+strings.Replace(google, "%s", "", 1)); err == nil ||
		!strings.Contains(err.Error(), "google.client_secret is required") {
		t.Fatalf("missing secret: error = %v", err)
	}

	// A redirect URI that is not a plain http(s) URL is refused.
	if _, err := load(t, minimal(`":8080"`)+strings.Replace(google, "http://127.0.0.1:9090/v1/google/callback", "127.0.0.1:9090/v1/google/callback", 1)); err == nil ||
		!strings.Contains(err.Error(), "google.redirect_uri") {
		t.Fatalf("relative redirect_uri: error = %v", err)
	}
}

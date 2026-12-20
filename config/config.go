package config

import "time"

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Database DatabaseConfig `yaml:"database"`
	Auth     AuthConfig     `yaml:"auth"`
	MCP      MCPConfig      `yaml:"mcp"`
	Mail     MailConfig     `yaml:"mail"`
	Calendar CalendarConfig `yaml:"calendar"`
	Google   GoogleConfig   `yaml:"google"`
	Log      LogConfig      `yaml:"log"`
}

type ServerConfig struct {
	// Address is where the web UI and API are served. One address, or
	// several (a YAML list) to listen on all of them — for example the usual
	// LAN address plus 127.0.0.1, which Google sign-in must be started from.
	Address         AddressList `yaml:"address"`
	InternalAddress string      `yaml:"internal_address"`
	// PublicURL is the externally-reachable base URL (scheme + host, no
	// trailing slash). Used as the OAuth issuer, the RFC 8707 resource
	// indicator audience, and to build discovery document URLs.
	PublicURL       string        `yaml:"public_url"`
	ReadTimeout     time.Duration `yaml:"read_timeout"`
	WriteTimeout    time.Duration `yaml:"write_timeout"`
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type AuthConfig struct {
	// JWTPrivateKey is the PKCS#8 PEM ES256 signing key (set ${JWT_PRIVATE_KEY}).
	JWTPrivateKey    string        `yaml:"jwt_private_key"`
	AccessTokenTTL   time.Duration `yaml:"access_token_ttl"`
	RefreshTokenTTL  time.Duration `yaml:"refresh_token_ttl"`
	RegistrationOpen bool          `yaml:"registration_open"`
	CookieDomain     string        `yaml:"cookie_domain"`
	CookieSecure     bool          `yaml:"cookie_secure"`
}

// MCPConfig configures the Model Context Protocol surface.
type MCPConfig struct {
	Enabled        bool          `yaml:"enabled"`
	AccessTokenTTL time.Duration `yaml:"access_token_ttl"`
	CodeTTL        time.Duration `yaml:"code_ttl"`
}

type MailConfig struct {
	// EncryptionKey encrypts IMAP passwords at rest (AES-256-GCM): 32 bytes,
	// base64-encoded (set ${MAIL_ENCRYPTION_KEY}). Generate with:
	// go run ./cmd/genkeys
	EncryptionKey string `yaml:"encryption_key"`
	// SendingEnabled gates SendMail, the web UI's Compose and Send button.
	// Sending is never an MCP tool. Off unless switched on deliberately.
	SendingEnabled bool `yaml:"sending_enabled"`
	// InitialFetch is how many of the newest messages to fetch per folder on
	// the first sync. Older messages backfill in the background.
	InitialFetch int `yaml:"initial_fetch"`
	// BackfillPage is how many older messages each background pass fetches.
	BackfillPage int `yaml:"backfill_page"`
	// PollInterval is how often each enabled account is checked for new mail
	// and flag changes.
	PollInterval time.Duration `yaml:"poll_interval"`
	// ConnectTimeout bounds dialing, the TLS handshake and login.
	ConnectTimeout time.Duration `yaml:"connect_timeout"`
	// SyncTimeout bounds a single sync pass over all folders of an account.
	SyncTimeout time.Duration `yaml:"sync_timeout"`
}

type CalendarConfig struct {
	// PollInterval is how often each enabled account's calendars are synced.
	PollInterval time.Duration `yaml:"poll_interval"`
	// SyncTimeout bounds a single sync pass over all calendars of an account.
	SyncTimeout time.Duration `yaml:"sync_timeout"`
}

// GoogleConfig holds the OAuth client used for "Sign in with Google", which
// connects one Google account as a Gmail mail account and a Google Calendar
// calendar account. Google sign-in is available only when client_id is set.
type GoogleConfig struct {
	// ClientID and ClientSecret come from an OAuth client of type "Desktop
	// app" in the Google Cloud console. Set the secret through the
	// environment: "${GOOGLE_CLIENT_SECRET}".
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	// RedirectURI is where Google sends the browser after the sign-in. It
	// must be a loopback address of the machine running Courier (Google only
	// allows a "Desktop app" client to redirect there) and must be registered
	// for the OAuth client.
	RedirectURI string `yaml:"redirect_uri"`
}

// Enabled reports whether Google sign-in is configured.
func (g GoogleConfig) Enabled() bool { return g.ClientID != "" }

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

func defaults() Config {
	return Config{
		Server: ServerConfig{
			Address:         AddressList{":8080"},
			InternalAddress: ":9090",
			ReadTimeout:     15 * time.Second,
			WriteTimeout:    30 * time.Second,
			ShutdownTimeout: 10 * time.Second,
		},
		Database: DatabaseConfig{
			Path: "./data/mail.db",
		},
		Auth: AuthConfig{
			AccessTokenTTL:   15 * time.Minute,
			RefreshTokenTTL:  720 * time.Hour,
			RegistrationOpen: false,
			CookieSecure:     true,
		},
		MCP: MCPConfig{
			Enabled:        true,
			AccessTokenTTL: 15 * time.Minute,
			CodeTTL:        60 * time.Second,
		},
		Mail: MailConfig{
			SendingEnabled: false,
			InitialFetch:   200,
			BackfillPage:   100,
			PollInterval:   60 * time.Second,
			ConnectTimeout: 30 * time.Second,
			SyncTimeout:    10 * time.Minute,
		},
		Calendar: CalendarConfig{
			PollInterval: 15 * time.Minute,
			SyncTimeout:  5 * time.Minute,
		},
		Google: GoogleConfig{
			RedirectURI: "http://127.0.0.1:8080/v1/google/callback",
		},
		Log: LogConfig{
			Level:  "info",
			Format: "text",
		},
	}
}

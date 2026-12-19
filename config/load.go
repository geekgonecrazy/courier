package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/geekgonecrazy/courier/core/secret"
	"gopkg.in/yaml.v3"
)

// Load reads YAML from path, expands ${VAR} references against the environment,
// and validates the result.
func Load(path string) (Config, error) {
	cfg := defaults()

	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}

	// Expand ${VAR} / $VAR before parsing so secrets can live in env.
	expanded := os.ExpandEnv(string(raw))

	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	var errs []error
	if c.Server.Address == "" {
		errs = append(errs, errors.New("server.address is required"))
	}
	if c.Database.Path == "" {
		errs = append(errs, errors.New("database.path is required"))
	}
	if c.Auth.JWTPrivateKey == "" {
		errs = append(errs, errors.New("auth.jwt_private_key is required (set ${JWT_PRIVATE_KEY} in env)"))
	}
	if c.Auth.AccessTokenTTL <= 0 {
		errs = append(errs, errors.New("auth.access_token_ttl must be positive"))
	}
	if c.Auth.RefreshTokenTTL <= 0 {
		errs = append(errs, errors.New("auth.refresh_token_ttl must be positive"))
	}
	if c.MCP.Enabled {
		if c.Server.PublicURL == "" {
			errs = append(errs, errors.New("server.public_url is required when mcp.enabled"))
		}
		if c.MCP.AccessTokenTTL <= 0 {
			errs = append(errs, errors.New("mcp.access_token_ttl must be positive"))
		}
		if c.MCP.CodeTTL <= 0 {
			errs = append(errs, errors.New("mcp.code_ttl must be positive"))
		}
	}
	if _, err := secret.ParseKey(c.Mail.EncryptionKey); err != nil {
		errs = append(errs, fmt.Errorf("mail.encryption_key: %w (generate with: go run ./cmd/genkeys)", err))
	}
	if c.Mail.InitialFetch <= 0 {
		errs = append(errs, errors.New("mail.initial_fetch must be positive"))
	}
	if c.Mail.BackfillPage <= 0 {
		errs = append(errs, errors.New("mail.backfill_page must be positive"))
	}
	if c.Mail.PollInterval <= 0 {
		errs = append(errs, errors.New("mail.poll_interval must be positive"))
	}
	if c.Mail.ConnectTimeout <= 0 {
		errs = append(errs, errors.New("mail.connect_timeout must be positive"))
	}
	if c.Mail.SyncTimeout <= 0 {
		errs = append(errs, errors.New("mail.sync_timeout must be positive"))
	}
	if c.Calendar.PollInterval <= 0 {
		errs = append(errs, errors.New("calendar.poll_interval must be positive"))
	}
	if c.Calendar.SyncTimeout <= 0 {
		errs = append(errs, errors.New("calendar.sync_timeout must be positive"))
	}
	return errors.Join(errs...)
}

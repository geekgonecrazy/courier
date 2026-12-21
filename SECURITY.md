# Security Policy

Courier stores mail, calendar data, and encrypted account credentials on your
own server. Please help keep it safe to self-host.

## Reporting a vulnerability

Do not open a public issue for security problems. Instead, use GitHub's private
vulnerability reporting for this repository:

https://github.com/geekgonecrazy/courier/security/advisories/new

Include the affected version/commit, a description of the issue, and steps to
reproduce. Please avoid including real mail content, passwords, or tokens; use
synthetic data where possible.

## Self-hosting notes

- Serve Courier behind HTTPS. Set `auth.cookie_secure: true` (the default) and
  use an HTTPS `server.public_url` in production.
- Keep `config.yaml`, your JWT signing key, and your mail encryption key
  private. Generate keys with `go run ./cmd/genkeys`; do not reuse example
  values.
- Keep `auth.registration_open: false` after bootstrapping your account and
  create users with `cmd/seed-user` or by temporarily opening registration.
- Back up `data/courier.db` securely. Account passwords and Google refresh
  tokens are encrypted at rest, but the database also contains your synced
  mail cache.
- Treat agent tokens (MCP connected apps) as sensitive. Revoke apps you no
  longer use in **Security & connected apps**.

# Contributing to Courier

Thanks for helping improve Courier. Bug reports, documentation fixes, and pull
requests are welcome.

## Reporting issues

- Search existing issues before opening a new one.
- Include the Courier version/commit, what you expected, what happened, and
  relevant logs with secrets and personal mail data removed.
- For security issues, follow [SECURITY.md](SECURITY.md) instead of opening a
  public issue.

## Development setup

Requirements:

- Go 1.25 or newer
- Node.js 20 or newer (for the SvelteKit frontend)
- `buf` CLI only if you change files under `models/**/*.proto`
  (`make proto` regenerates the committed Go code)

```bash
cp config.yaml.example config.yaml
go run ./cmd/genkeys
export JWT_PRIVATE_KEY='...'
export MAIL_ENCRYPTION_KEY='...'
make web          # build the frontend into webfs/dist
go run ./cmd/server
```

For the Vite dev server instead, run `cd web && npm run dev` and open
`http://localhost:5173` (it proxies `/v1` to the backend on `:8080`).

## Before opening a pull request

```bash
gofmt -w $(git ls-files '*.go')
go test ./...
go vet ./...
cd web
npm run check
npm run build
node scripts/check-build-assets.mjs
```

- Keep changes focused and add tests for behavior changes.
- Use synthetic fixtures in tests (for example `example.com` addresses); never
  commit real credentials, tokens, mail, or personal data.
- Do not commit `config.yaml`, `data/`, keys, logs, or build outputs; they are
  covered by `.gitignore`.
- If you change an API or MCP tool, update the `.proto` files and regenerate
  with `make proto`.
- Describe the user-visible change in the pull request.

By contributing, you agree that your contributions are licensed under the
project's [MIT License](LICENSE).

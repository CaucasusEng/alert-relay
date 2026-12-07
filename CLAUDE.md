# alert-relay: guide for agents

Go 1.27 service that receives Grafana and Prometheus Alertmanager webhooks, renders them with per-endpoint templates and delivers them through a database-backed queue to Telegram and WhatsApp. It has an admin web UI (plain JavaScript, no framework). The full user guide is `docs/webhook/README.md`.

## Rules

- **Never run `git add` or `git commit`** unless the user asks. Leave changes in the working tree.
- **Use `make`, not hand-built commands.** The Makefile already sets `CGO_ENABLED=0`, the right flags and the pinned tool versions. A long `go test`, `golangci-lint` or `npx` line you typed yourself is usually wrong and always noisier. Run `make help` to see every target.
- **Run the smallest thing that proves your change**, then the broader check once at the end (see below).
- Keep output short: pipe long output through `| tail -n 40`, and read failures, not passes.

## Which command for which job

| I want to | Run |
| --- | --- |
| Test one package | `make test PKG=./internal/render` |
| Test one test | `make test PKG=./internal/render RUN=TestFit` |
| Test everything (SQLite; Postgres tests skip without Docker) | `make test` |
| Fix formatting and auto-fixable lint (Go and web) | `make fix` |
| Lint Go and web | `make lint` |
| Extra Go linters on non-test code (staticcheck, nilaway, errcheck, shadow, wrapcheck, deadcode, revive; pinned in `tools/go/go.mod`) | `make lint-extra`, or one: `make lint-nilaway` |
| Lint or format only the web JS/CSS | `make lint-web`, `make fix-web`, `make fmt-web-check` |
| Everything CI checks (format, lint, tests, vuln, gosec) | `make check` |
| Check that every config key is in the README | `make docs-check` |
| Run the app locally with live reload | `make dev` (http://localhost:8080, SQLite, `config.dev.yaml`) |
| Run with Postgres and Redis | `make dev-full` |
| Real Grafana and Alertmanager sending to the dev server | `make dev-senders-up`, `make dev-senders-alerts`, `make dev-senders-down` |
| Build the release binary (minified web assets) | `make build` |
| Docker smoke test | `make docker-smoke` |
| Lint the Dockerfile | `make docker-lint` |
| Release an image | Never tag or push yourself. The user runs `make check`, then tags `vX.Y.Z` on `main`; `.github/workflows/release.yml` builds, scans, pushes and signs the image only if the whole CI passed. |
| Update render goldens after an intended change | `make golden-update`, then review the diff |
| Clean build output | `make clean` |

**Order that works:** edit, `make test PKG=...` for the package you touched, `make fix`, and at the end `make check`. `make fix` runs `go fix`, `gofmt -s`, `go mod tidy`, `golangci-lint --fix`, the web ESLint and Prettier, and `go vet`, so you rarely need to run those yourself.

## Things that save time

- First use in a fresh checkout: `make web-tools` (installs the pinned ESLint and Prettier in `tools/web`).
- `make test` runs Postgres tests only when Docker is running or `ALERT_RELAY_TEST_PG_DSN` is set. To make a skip fail, set `ALERT_RELAY_REQUIRE_PG=1`; for Redis, `ALERT_RELAY_REQUIRE_REDIS=1`.
- The race detector (`make test-race`) needs cgo and Linux. It runs in CI only.
- `go build ./...`, `go test ./...` and `make dev` serve the readable web sources. The minified assets (`internal/httpapi/web/dist/`, git-ignored) exist only for `make build`, the Dockerfile and CI.
- Screenshots and browser-test output are git-ignored. Do not add images to the repository.

## Code conventions

- **Config:** `internal/config/schema.go` is the single source of truth. Adding a key means updating `DefaultConfig`, `deploy/config.example.yaml`, the table in `docs/webhook/README.md` (every key written as `` `key` ``) and the key count in `internal/config/example_test.go`. `make docs-check` tells you if you missed one.
- **Database:** hand-written SQL, one migration per dialect (SQLite and PostgreSQL) in `internal/store/*/migrations`. Anything stored must work on both. The shared contract tests are in `internal/store/storetest`.
- **Secrets** are never logged, never put in URLs and never read from flags. Use `internal/secrets`.
- **Web JS** (`internal/httpapi/web/static`) follows ESLint rules that fail the build:
  - braces on every `if`, `else` and loop;
  - no nested ternaries and no ternary or `&&` used as a statement;
  - `const` and `let`, never `var`;
  - no `innerHTML`, `outerHTML` or similar: server text goes in with `textContent` or `AR.h()`;
  - a JSDoc block on every named function, and a `@file` block on every file.

  Shared data shapes are typedefs in `tools/web/types/api.js`. No inline scripts or styles (strict CSP).
- **Comments** describe what the code does and why, in plain words. No plan or review codes, no instructions to the reader.
- **WhatsApp** uses the unofficial `whatsmeow` client on purpose. Be careful with anything that sends or lists contacts: it can get an account banned. Never put real phone numbers or chat names in code, tests or logs.

## Layout

```
cmd/alert-relay/        entry point and subcommands (serve, config check, hash-password, gen-key)
internal/app/           wiring and dev tooling
internal/config/        koanf config, validation, defaults
internal/source/        Grafana and Alertmanager parsers, auto-detect
internal/pipeline/ routing/ dedupe/ render/ tags/   alert processing
internal/queue/         database-backed outbox, optional Redis accelerator
internal/provider/      telegram/ and whatsapp/
internal/store/         sqlite/ postgres/ and the shared storetest/
internal/httpapi/       ingest/ (webhooks), admin/ (JSON API), web/ (UI)
deploy/                 Dockerfile, compose files, example configs, dev senders
test/                   security and end-to-end tests
tools/web/              pinned ESLint and Prettier for the web code (not part of the Go build)
```

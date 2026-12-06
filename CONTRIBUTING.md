# Contributing to alert-relay

Thanks for helping. Bug reports, ideas, documentation fixes and code are all welcome. This page explains how to get set up and what a good change looks like.

## Report a problem or suggest something

- **Bug or something confusing:** open an issue with the **Bug report** form. The form asks for the few facts that let us reproduce it.
- **Idea:** open an issue with the **Feature request** form. Describe the problem first; the solution can come second.
- **Security problem:** do not open a public issue. Follow [SECURITY.md](SECURITY.md).
- **Large change:** please open an issue before you write the code, so we can agree on the approach and you do not spend time on something that will not fit.

Before you post logs or payloads, remove secrets: bot tokens, webhook secrets, passwords, encryption keys, and phone numbers or chat names from WhatsApp. Alert Relay hides secrets in its own logs, but a copied config file or payload may still contain them.

## Set up

You need Go 1.27 and GNU Make. Node 22 is needed for the web lint tools. Docker is optional (PostgreSQL and Redis tests, the Docker smoke test).

```bash
make web-tools    # once: installs the pinned ESLint and Prettier in tools/web
make dev          # runs the app on http://localhost:8080 with live reload (login: admin / dev-password)
make dev-demo     # optional: fills the dev database with fake demo data
```

`make help` lists every target. On Windows use Git Bash for `make`.

## Make a change

1. Fork the repository and create a branch from `main`.
2. Make the change, with a test that fails without it.
3. Run the small test while you work: `make test PKG=./internal/render RUN=TestName`.
4. Run `make fix` (formats and fixes Go and web code), then `make check` (everything CI runs: format, lint, tests, vulnerability scan, gosec).
5. Open a pull request. The template lists what a reviewer looks for.

CI must be green before a pull request is merged. The race detector and some Linux-only tests run only in CI.

## What a good change looks like

- **Small and focused.** One topic per pull request. Unrelated clean-ups go in their own.
- **Tested.** Bug fixes get a regression test. Store (database) code is tested for both SQLite and PostgreSQL through `internal/store/storetest`.
- **Documented.** If a user can see the change, update `docs/webhook/README.md`. A new configuration key needs all of these: the default in `internal/config/schema.go`, the line in `deploy/config.example.yaml`, the table row in the README (the key written as `` `key` ``), and the key count in `internal/config/example_test.go`. `make docs-check` tells you if one is missing.
- **Safe with secrets.** Secrets are never logged, never put in URLs and never read from command-line flags. Use `internal/secrets`.
- **Careful with WhatsApp.** The WhatsApp provider uses an unofficial client, and sending or listing contacts can get an account restricted. Do not put real phone numbers or chat names in code, tests, fixtures or screenshots.
- **Simple for the people who use the admin.** The web admin is written for non-technical users: short plain sentences, no jargon, and it must work on a phone.
- **Readable code and comments.** Comments say what the code does and why, in plain words.

### Go

`make fix` runs `go fix`, `gofmt -s`, `go mod tidy`, `golangci-lint` and `go vet`. Database changes are hand-written SQL with one migration per dialect in `internal/store/sqlite/migrations` and `internal/store/postgres/migrations`. Expected render output lives in golden files; after an intended change run `make golden-update` and review the diff.

### Web admin (JavaScript, CSS, HTML)

The admin is plain JavaScript with no framework. `make lint-web` enforces these rules, and `make fix-web` formats the code:

- Braces on every `if`, `else` and loop.
- No nested ternaries, and no ternary or `&&` used as a statement.
- `const` and `let`, never `var`.
- No `innerHTML` or similar: put server text in with `textContent` or `AR.h()`.
- A JSDoc block on every named function and a `@file` block on every file. Shared data shapes are typedefs in `tools/web/types/api.js`.
- No inline scripts or styles (the Content Security Policy forbids them).

## Commits and pull requests

- Write the commit subject in the imperative and keep it short ("Add retry button to failed messages"). Use the body to explain why.
- Describe in the pull request what changed and how you checked it. Screenshots help for visible changes.
- Be ready for review comments; they are about the change, not about you.

## License

By contributing you agree that your contribution is released under the [MIT License](LICENSE) that covers this project.

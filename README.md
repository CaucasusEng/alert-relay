# alert-relay

A small service that receives alerts from **Grafana** and **Prometheus Alertmanager** and sends them as readable messages to **Telegram** and **WhatsApp**.

- One webhook URL per destination: `/webhook/{service}/{endpoint_id}`. Point Grafana or Alertmanager at it; the format is detected for you.
- A simple web admin: add a destination, pick a chat or group from a list, preview the message, send a test.
- Message templates, routing rules, muting, tags (`?env=prod`) and de-duplication, set per endpoint.
- Messages go through a database-backed queue with retries, so a restart or an outage does not lose alerts. SQLite or PostgreSQL; Redis is optional.
- One static binary, no C toolchain needed. Secrets are encrypted at rest.

> **WhatsApp uses an unofficial client** ([whatsmeow](https://github.com/tulir/whatsmeow)). WhatsApp does not offer a public API for this, and it can restrict accounts that automate messages. Use a number you can afford to lose, and read the warning in the guide before enabling it. Telegram uses the official Bot API.

## Try it locally

You need Go 1.27, GNU Make and Node 22 (Node only for the web lint tools).

```bash
make web-tools        # once: installs the pinned ESLint and Prettier
make dev              # http://localhost:8080 with live reload, SQLite, a throwaway dev config
```

Sign in with `admin` / `dev-password` (a public throwaway login that works only in dev mode). `make dev-demo` fills the database with fake demo data, `make dev-full` adds PostgreSQL and Redis in Docker, and `make dev-senders-up` starts a real Grafana and Alertmanager that send random alerts to it.

## Run it for real

```bash
make build            # bin/alert-relay with minified web assets
docker compose -f deploy/docker-compose.yml up -d    # or build the image: make docker-build
```

Tagged releases (`v1.2.3`) are published as signed multi-arch images at `ghcr.io/noobforal/alert-relay`, and only after all lint, tests and security checks passed. Run one with the example in the guide, section 2.3a.

The admin pages do not have to face the internet: the Compose file serves them on their own loopback-only port (`http://localhost:8081`) and exposes only the webhook port, and `admin.enabled=false` switches them off once you are done; see [Keeping the admin private](docs/webhook/README.md#147-keeping-the-admin-private).

Setup needs an admin password hash and an encryption key (`alert-relay hash-password`, `alert-relay gen-key`). Step by step, with every config key, is in the guide: **[docs/webhook/README.md](docs/webhook/README.md)**.

## Develop

| Command | What it does |
| --- | --- |
| `make test` | All tests. Narrow it: `make test PKG=./internal/render RUN=TestName` |
| `make fix` | Format and auto-fix Go and web code |
| `make lint` | Go lint (golangci-lint) and web lint (ESLint, Prettier) |
| `make check` | Everything CI runs: format, lint, tests, govulncheck, gosec |
| `make docs-check` | Every config key must be in the guide |
| `make help` | The full list |

The web admin is plain JavaScript with strict rules (braces always, no nested ternaries, JSDoc on every function, no `innerHTML`). `make lint-web` checks them. How to contribute: [CONTRIBUTING.md](CONTRIBUTING.md). Security reports: [SECURITY.md](SECURITY.md). Notes for coding agents: [CLAUDE.md](CLAUDE.md).

## Documentation

- [User and operator guide](docs/webhook/README.md): setup, configuration reference, templates, routing, security, operations, troubleshooting.
- [Sender payload formats](docs/webhook/PAYLOADS.md): what Grafana and Alertmanager actually send.
- [Security review](docs/webhook/SECURITY-REVIEW.md).
- [Example configuration](deploy/config.example.yaml): every key with its default.

## License

[MIT](LICENSE). The libraries Alert Relay uses have their own licenses; the unofficial WhatsApp client, whatsmeow, is under MPL-2.0.

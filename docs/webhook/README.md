# Alert Relay

Alert Relay receives alert webhooks from **Grafana** and **Prometheus Alertmanager** and delivers them as readable messages to **Telegram** and **WhatsApp**. It is one static Go binary (no CGO) with a small web admin, a durable delivery queue, retries, deduplication, routing rules, per-endpoint message templates, and optional Prometheus metrics.

This document is the user and operator guide. The verified sender payload formats are in [PAYLOADS.md](PAYLOADS.md); the security review is in [SECURITY-REVIEW.md](SECURITY-REVIEW.md).

> **WhatsApp warning.** WhatsApp support uses **whatsmeow, an UNOFFICIAL client** of the WhatsApp multi-device protocol. WhatsApp offers no official way to do this. Using it **can violate WhatsApp's Terms of Service and the linked phone number can be banned**. Use a dedicated number, keep volumes low, and message only people who expect it. See [section 10](#10-whatsapp-setup).

## Contents

1. [What it is](#1-what-it-is)
2. [Quick start](#2-quick-start)
3. [The web admin, step by step](#3-the-web-admin-step-by-step)
4. [Configuration reference](#4-configuration-reference)
5. [Grafana setup guide](#5-grafana-setup-guide)
6. [Alertmanager setup guide](#6-alertmanager-setup-guide)
7. [Source auto-detect](#7-source-auto-detect)
8. [Telegram setup](#8-telegram-setup)
9. [Message templates](#9-message-templates)
10. [WhatsApp setup](#10-whatsapp-setup)
11. [Routing rules and muting](#11-routing-rules-and-muting)
    - [Tags: per-request labels](#11a-tags)
12. [Deduplication and repeat suppression](#12-deduplication-and-repeat-suppression)
13. [Queue, retries, dead letters and backpressure](#13-queue-retries-dead-letters-and-backpressure)
14. [Security model](#14-security-model)
15. [Metrics, logging and health](#15-metrics-logging-and-health)
16. [API reference summary](#16-api-reference-summary)
17. [Operations: backup, restore, upgrade, retention](#17-operations-backup-restore-upgrade-retention)
18. [Troubleshooting](#18-troubleshooting)
19. [FAQ](#19-faq)
20. [Known limitations](#20-known-limitations)
21. [Command reference](#21-command-reference)

---

## 1. What it is

```text
 Grafana ──┐                                     ┌─> Telegram (Bot API)
           ├─ POST /webhook/<service>/<id> ─> Alert Relay ─┤
 Alertmanager ┘   (secret per endpoint)        queue + retries └─> WhatsApp (whatsmeow, unofficial)
```

For every webhook request Alert Relay does this, in order:

1. **Authenticates** the request with the endpoint's secret (bearer, basic, custom header, or Grafana HMAC).
2. **Parses** the body (Grafana unified and legacy alerting, Alertmanager payload version 4), with auto-detect if you do not say which sender it is.
3. **Routes** each alert through your rules (deliver, deliver elsewhere, or mute).
4. **Renders** a message with the endpoint's template (a safe built-in default is provided).
5. **Queues** the message in the database in one transaction, and answers `202`.
6. A background worker **delivers** it, retrying with exponential backoff, and keeps a **delivery log**.

Main building blocks:

| Concept | Meaning |
| --- | --- |
| Endpoint | One webhook URL plus a secret. It has a source (Grafana, Alertmanager, auto), a destination (Telegram chat or WhatsApp number or group), an optional template, rules, and limits. |
| Connection | A stored credential shared by endpoints. Today: a Telegram bot token (shown in the UI as a "bot"). |
| Delivery | One message to one destination. States: pending, leased (being sent), delivered, dead, muted, suppressed, cancelled. |
| Rule | An ordered match plus an action (deliver, deliver with another destination or template, or mute). |

The simple flow: **create endpoint, choose source, copy URL, paste it into Grafana or Alertmanager, send a test, done.**

## 2. Quick start

### 2.1 Prerequisites

You need three secrets before the first start. Nothing secret has a default, and none is ever read from a command-line flag.

| Secret | Create it with | Config key / environment variable |
| --- | --- | --- |
| Admin password hash | `alert-relay hash-password` (reads the password from stdin; on a terminal it prompts twice without echo) | `admin.password_hash` / `ALERT_RELAY_ADMIN__PASSWORD_HASH` |
| Encryption key (AES-256) | `alert-relay gen-key` (prints base64 of 32 random bytes; hint on stderr) | `crypto.keys.<id>` / `ALERT_RELAY_CRYPTO__KEYS__K1`, plus `crypto.active_key_id` / `ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID` |
| Admin user name | choose one | `admin.username` / `ALERT_RELAY_ADMIN__USERNAME` |

**Back up the encryption key.** If it is lost, every stored bot token and endpoint secret becomes unreadable (see [17](#17-operations-backup-restore-upgrade-retention)).

### 2.2 From source (SQLite, no external services)

Requires Go 1.27 (the repository pins toolchain `go1.27.4`) and GNU Make. Everything builds with `CGO_ENABLED=0`; `make` sets it for you.

```bash
make build                                   # release build: bin/alert-relay with minified web assets (see 2.5)

export ALERT_RELAY_ADMIN__USERNAME=admin
export ALERT_RELAY_ADMIN__PASSWORD_HASH="$(./bin/alert-relay hash-password)"
export ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID=k1
export ALERT_RELAY_CRYPTO__KEYS__K1="$(./bin/alert-relay gen-key)"
export ALERT_RELAY_SERVER__PUBLIC_URL=http://localhost:8080
export ALERT_RELAY_ADMIN__COOKIE_SECURE=false    # only because this is plain HTTP on localhost

./bin/alert-relay config check               # validate; prints the effective config, secrets redacted
./bin/alert-relay serve                      # same as running with no command
```

Open <http://localhost:8080>, sign in, and follow [section 3](#3-the-web-admin-step-by-step). The database is created at `./data/alert-relay.db` and migrated automatically (`database.migrate` is on by default).

PowerShell equivalent of the exports: `$env:ALERT_RELAY_ADMIN__USERNAME = "admin"`, and so on; `hash-password` and `gen-key` work the same.

You can use a config file instead of (or together with) environment variables. Start from `deploy/config.example.yaml` (every key with its default), keep secrets in the environment, and pass `--config path/to/config.yaml` or set `ALERT_RELAY_CONFIG`. See [section 4](#4-configuration-reference).

Useful `make` targets: `make run` (build, then `serve --config config.yaml`; override with `CONFIG=path`), `make test`, `make check` (format check, lint of the Go and the web code, tests, vulnerability scan, gosec), `make docs-check`, `make help`.

### 2.3 Docker Compose

`deploy/docker-compose.yml` defines three variants (SQLite, Postgres, and Postgres with Redis as the queue transport, see [13.1](#131-queue-backends)). All mount `deploy/config.example.yaml` read-only at `/etc/alert-relay/config.yaml` and take settings and secrets from `deploy/.env`.

```bash
docker build -f deploy/Dockerfile -t alert-relay:dev .          # helper image for the two commands below
docker run --rm -it alert-relay:dev hash-password               # prompts twice, prints the hash
docker run --rm alert-relay:dev gen-key                         # prints the key

cp deploy/.env.example deploy/.env
# edit deploy/.env: ADMIN_PASSWORD_HASH (keep the single quotes: the hash contains "$"),
#                   CRYPTO_KEY_K1, and optionally PUBLIC_URL, BIND_ADDR, HTTP_PORT, ADMIN_PORT, ADMIN_PUBLIC_URL, COOKIE_SECURE

make compose-up-sqlite        # one container, SQLite on the alert-relay-data volume
make compose-up-redis         # Postgres + Redis profile (also needs REDIS_PASSWORD in deploy/.env)
make compose-down             # stop all variants; volumes are kept
```

Notes:

- **Two ports.** The webhook listener is published on `127.0.0.1:8080` by default (`BIND_ADDR`, `HTTP_PORT`); it serves only `/webhook/*`, `/healthz` and `/readyz`. The **admin** has its own listener (`admin.listen=0.0.0.0:8081` inside the container), published **on the host's loopback only**: open **http://localhost:8081** to sign in and do the first setup. To reach it from another machine use an SSH tunnel or a VPN (see [section 14.7](#147-keeping-the-admin-private)); do not publish it on the internet. Change the host port with `ADMIN_PORT`; then set `ADMIN_PUBLIC_URL` to the address you type in the browser (it feeds `admin.public_url`, which the CSRF origin check uses). Expose only the webhook port to your network, behind a TLS-terminating reverse proxy: set `PUBLIC_URL=https://...` (the webhook address), and add your proxy to `server.trusted_proxies` (edit the mounted config file, or add `ALERT_RELAY_SERVER__TRUSTED_PROXIES` to the service environment).
- `COOKIE_SECURE` defaults to `true` in the Compose file, which works on `http://localhost`. For any other plain-HTTP admin address set it to `false` (development only); it is refused when `ADMIN_PUBLIC_URL` is https.
- The image runs as UID 65532 on a distroless base, runs from `/` (so the default `database.path` is `/data/alert-relay.db`), declares `VOLUME /data` (mode 0700, files created 0600 by the binary), and has a `HEALTHCHECK` that runs `alert-relay healthcheck`. Keep `/data` on a volume: it also holds the WhatsApp session.
- Start **one** of the alert-relay services (they publish the same port). Run **one replica** per WhatsApp session, and one process per SQLite file. Several replicas on one Postgres (with or without Redis) are supported for the queue; see [13.1](#131-queue-backends).
- The Redis profile runs `redis:7-alpine` (pinned by digest) with a password, no persistence and no published port; `REDIS_PASSWORD` is a secret in `deploy/.env`.
- `make docker-smoke` builds the image, starts the SQLite variant with throw-away secrets, posts a fixture, and expects `202`.
- The Compose services run with a read-only root file system, all capabilities dropped and `no-new-privileges`; only the `/data` volume is writable. `make docker-lint` checks the Dockerfile with hadolint.

### 2.3a Published image and releases

Every version tag (`v1.2.3`) that is on `main` and whose CI run is green is built and published to the GitHub container registry for `linux/amd64` and `linux/arm64`:

```bash
docker pull ghcr.io/noobforal/alert-relay:1.2.3       # an exact version; 1.2 and 1 follow the newest 1.2.x and 1.x.y
docker pull ghcr.io/noobforal/alert-relay:latest      # the newest release (never a -rc)
```

Run it with the same secrets as in [2.1](#21-prerequisites). The image needs nothing writable except the `/data` volume. It uses two ports: `8080` receives the alert webhooks (publish it to the network your senders are on, or to localhost behind a reverse proxy) and `8081` is the admin (publish it only to `127.0.0.1` or a private network; see [14.7](#147-keeping-the-admin-private)):

```bash
docker run -d --name alert-relay --restart unless-stopped \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -p 8080:8080 -p 127.0.0.1:8081:8081 -v alert-relay-data:/data \
  -e ALERT_RELAY_ADMIN__LISTEN=0.0.0.0:8081 \
  -e ALERT_RELAY_ADMIN__PUBLIC_URL=http://localhost:8081 \
  -e ALERT_RELAY_ADMIN__USERNAME=admin \
  -e ALERT_RELAY_ADMIN__PASSWORD_HASH='<output of alert-relay hash-password>' \
  -e ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID=k1 \
  -e ALERT_RELAY_CRYPTO__KEYS__K1='<output of alert-relay gen-key>' \
  -e ALERT_RELAY_SERVER__PUBLIC_URL=http://localhost:8080 \
  -e ALERT_RELAY_ADMIN__COOKIE_SECURE=false \
  ghcr.io/noobforal/alert-relay:1.2.3
```

Each release image carries a software bill of materials and build provenance, and is signed with cosign (keyless, by the release workflow). To check a signature before you run an image:

```bash
cosign verify ghcr.io/noobforal/alert-relay:1.2.3 \
  --certificate-identity-regexp '^https://github.com/NoobforAl/alert-relay/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Before 1.0, minor versions (`0.2.0`) may change things; pin an exact version.

**Releasing (maintainers).** Run `make check`, then `git tag v1.2.3 && git push origin v1.2.3`. The `release` workflow (`.github/workflows/release.yml`) refuses a tag that is not a version or not on `main`, runs the whole CI workflow on that commit, lints the Dockerfile, scans the image for fixable high and critical vulnerabilities, checks that both architectures build, and only then pushes and signs. Nothing is published if any step fails. "Run workflow" on the Actions tab does the same checks without publishing. A `-rc` tag (`v1.2.3-rc.1`) publishes that exact tag but not `latest`.

### 2.4 PostgreSQL

Set `database.driver=postgres` and the connection string in `database.dsn` (secret: environment or file only, no flag):

```bash
export ALERT_RELAY_DATABASE__DRIVER=postgres
export ALERT_RELAY_DATABASE__DSN='postgres://relay:PASSWORD@db:5432/relay?sslmode=disable'
```

Rules checked at startup: `database.dsn` is required and must parse as a Postgres connection string; `database.path` and `database.sqlite.*` must be unset (left at their defaults); `database.max_conns` (default 20), `min_conns` and `conn_max_lifetime` tune the pool. With `database.migrate=true` the schema is migrated at start. `deploy/docker-compose.yml` has a `postgres` + `alert-relay` variant (`make compose-up`, needs `POSTGRES_PASSWORD` in `deploy/.env`, URL-safe characters only).

When you run the **image** with Postgres, the image sets no database environment variable (only the compose SQLite service sets `ALERT_RELAY_DATABASE__PATH`); do not set it together with `database.driver=postgres` (`database.path: must be unset when database.driver=postgres`).

**PostgreSQL status: implemented and verified.** The Postgres store passes the same contract suite as SQLite (about 200 cases, including concurrent claim exclusivity, schema parity with SQLite, migrations up and down, and the whatsmeow session-store upgrade) against real `postgres:16-alpine` containers, and the Compose Postgres variant passes `make docker-smoke`. Postgres is the choice for running more than one instance or for larger volumes; SQLite is the zero-setup default.

### 2.5 Development

```bash
make dev        # copies deploy/config.dev.yaml to ./config.dev.yaml on first run and starts the service
```

#### Development modes

Run one of the two modes at a time (both listen on `127.0.0.1:8080`):

| Command | What runs | Config copy |
| --- | --- | --- |
| `make dev` | SQLite file `./data/alert-relay.dev.db`, in-process queue | `./config.dev.yaml` |
| `make dev-full` | PostgreSQL and the Redis queue in Docker, then the service with live reload | `./config.dev.full.yaml` |
| `make dev-private` | like `make dev`, but the admin is on its own `127.0.0.1:8081` and the webhooks on `127.0.0.1:8082` (the private-admin layout of [14.7](#147-keeping-the-admin-private)) | `./config.dev.yaml` |
| `make dev-demo` | seeds the demo data (below) into the `make dev` database; repeatable | `./config.dev.yaml` |
| `make dev-demo-full` | deletes and re-seeds the demo data in the PostgreSQL dev database | `./config.dev.full.yaml` |
| `make dev-senders-up` | creates two endpoints on the running dev server and starts a real Grafana (`:3000`) and Alertmanager (`:9093`) in Docker that send to them | `deploy/docker-compose.senders.yml` |
| `make dev-senders-alerts` | fires random alerts through Alertmanager until Ctrl-C (Grafana's three random-walk rules fire and resolve by themselves); needs Python 3 | - |
| `make dev-senders-down` | stops both senders and deletes the generated configs | - |
| `make dev-infra-up` | starts only the Docker containers and waits until they are healthy | none |
| `make dev-infra-down` | stops the containers, keeps the PostgreSQL data | none |
| `make dev-infra-reset` | stops the containers and deletes the PostgreSQL data | none |

The containers come from `deploy/docker-compose.dev.yml` (Compose project `alert-relay-dev`, so they never touch other projects): PostgreSQL on `127.0.0.1:55432` (database `relay`, user `relay`, password `dev-only-pg-password`, data in the named volume `alert-relay-dev_pgdata`) and Redis on `127.0.0.1:56379` (password `dev-only-redis-password`, no persistence). Both are bound to loopback and use published throwaway passwords, for development only. The make targets print a clear error when Docker is not running.

Each mode has its own git-ignored config copy, created once from `deploy/config.dev.yaml` or `deploy/config.dev.full.yaml` and never overwritten; when your copy differs from the shipped file the target prints `config.dev.yaml differs from deploy/config.dev.yaml: delete it to pick up the latest dev defaults` (or the same for `config.dev.full.yaml`). The header of `deploy/config.dev.yaml` lists every feature switch (WhatsApp pairing in the terminal versus the web admin, stored payloads, the metrics token, the log level, and so on).

`make dev` uses live reload when [air](https://github.com/air-verse/air) is installed and plain `go run` otherwise. The development config is for local use only: login `admin` / `dev-password`, a public throw-away encryption key, plain-HTTP cookies, metrics on (token-protected), WhatsApp enabled but idle (nothing connects and no QR code is printed until you press **Pair** in the web admin). Never reuse any of those values. `make dev` never overwrites an existing `./config.dev.yaml`; when it differs from `deploy/config.dev.yaml` it prints `config.dev.yaml differs from deploy/config.dev.yaml: delete it to pick up the latest dev defaults`.

Because a fresh database has no endpoints, you can seed one from the command line. **Development only; never run it against a production database:**

```bash
ALERT_RELAY_ALLOW_DEV=1 ALERT_RELAY_DEV_BOT_TOKEN=<telegram bot token> \
  go run ./cmd/alert-relay dev seed --config config.dev.yaml --chat-id <chat id> [--source alertmanager|grafana|auto] [--name dev]
```

It prints the endpoint id, URL, a bearer secret (shown once), and a ready-to-paste `curl` command.

#### Demo data

To see what the web admin looks like with real content, fill the development database (SQLite for `make dev-demo`, PostgreSQL for `make dev-demo-full`) with a demo dataset (**development only**; it refuses non-loopback listeners and needs `ALERT_RELAY_ALLOW_DEV=1`, which the `make` targets set):

```bash
make dev-demo           # seed the demo data (safe to repeat: it changes nothing the second time)
make dev-demo-reset     # delete the demo data, then seed it again
```

It creates a Telegram connection `Demo: Ops bot` (fake token) and the endpoints `Demo: Production Grafana`, `Demo: Infrastructure Alertmanager` (a mute rule, a rule that routes critical alerts to a second chat, a rule with its own template, a custom endpoint template and 5 minutes of repeat suppression), `Demo: Staging (auto-detect)`, `Demo: Billing` (dead letters: "chat not found"), `Demo: Old test endpoint` (disabled) and, when `whatsapp.enabled=true`, `Demo: On-call WhatsApp` (waiting for a paired phone). About 60 deliveries with attempts and request-log rows are spread over the last 7 days: delivered, retrying, dead (permanent and exhausted), cancelled, muted and suppressed, plus accepted, duplicate, invalid and unrecognized requests. The rows come out of the real pipeline and queue store with a fake clock, so the message texts are what production renders. Rows that are still pending are scheduled at least 6 hours ahead, so the dev server never sends them to Telegram with the fake token. The command prints each endpoint's URL and bearer secret (throwaway values; a repeated run prints them again) and the login hint.

`--reset` deletes exactly the objects whose names start with `Demo: ` (with their rules, secrets, deliveries and requests) and nothing else. The retention job may later clear old stored payloads, as for any data. Run `go run ./cmd/alert-relay dev demo [--reset] --config config.dev.yaml` with `ALERT_RELAY_ALLOW_DEV=1` to do the same without `make`.

`make fix` runs `go fix`, `gofmt -s -w .`, `go mod tidy`, `golangci-lint ... --fix` and, when the web tools are installed, `eslint --fix` and `prettier --write` on the **whole** repository; do not run it while other people have uncommitted work in the tree.

#### Build: readable for development, minified for release

`go build ./...`, `go test ./...` and `make dev` embed the **readable** files of `internal/httpapi/web/static` and serve them as they are, so the browser shows code you can read and the debugger lines up. Only release builds embed minified copies:

| Command | Embeds | Use |
|---|---|---|
| `go build ./cmd/alert-relay`, `make dev`, `go test ./...` | readable sources (default, no extra step) | development |
| `make build` (`make assets`, then `go build -trimpath -buildvcs=false -tags minassets -ldflags "-s -w ..."`) | minified CSS and JS from `internal/httpapi/web/dist/` (git-ignored, regenerated every time) | release |
| `deploy/Dockerfile` | the same as `make build`, with the same flags | image |

`make assets` runs `go run ./internal/httpapi/web/gen dist`, which minifies `static/` with a pinned `tdewolff/minify` release (downloaded by `go run`, never a dependency of the module, never in the binary) and runs `node --check` on every minified script when Node is installed. A `minassets` build without `dist/` fails to compile; it never falls back to old files. Minifying does not add inline scripts or styles, so the strict Content-Security-Policy is unchanged, and the file names stay fingerprinted (`core.<hash>.js`, the hash of the bytes served). The strong ETag and the gzip variant are derived from the same bytes. The templates are not minified: they are 9 KB and already compact.

The server sends `.css`, `.js` and `.svg` gzip-compressed (compressed once at start-up, only when that is smaller) when the request allows it (`Accept-Encoding: gzip` or `*`, not `q=0`), with `Vary: Accept-Encoding`, the right `Content-Length` and a separate ETag for the gzip variant. Requests with a `Range` header get the plain bytes. Pages, API answers and the event stream are never compressed. There is no Brotli (it needs a dependency).

#### Web code: lint, format, JSDoc

The page scripts, the CSS, the Playwright walkthrough scripts (`internal/httpapi/web/webtest/walkthrough/*.mjs`) and the HTML templates have one toolchain, pinned in `tools/web/package-lock.json` (eslint, `eslint-plugin-jsdoc`, prettier at exact versions; not part of the Go build and not embedded). Settings live in `.editorconfig`, `.prettierrc.json` and `tools/web/eslint.config.mjs`.

```bash
make web-tools          # npm ci --prefix tools/web (needs Node 22)
make lint-web           # eslint (--max-warnings 0) + prettier --check + template check; exits nonzero on any problem
make fix-web            # eslint --fix, then prettier --write, then the template normaliser (also part of make fix)
make fmt-web            # prettier --write on JS, CSS and .mjs, and the template normaliser
make lint-web-selftest  # lints tools/web/selftest/bad.js and checks that every rule below fires
```

`make lint` and `make check` include `lint-web`; CI runs `make web-tools`, `make lint-web` and `make lint-web-selftest`. Output is one line per problem: `file:line:col message [rule]`.

HTML templates mix HTML with Go template actions, and prettier fails on `base.html`, so they are not run through it. `make fmt-web` runs a small normaliser instead (`internal/httpapi/web/webfmt`: LF line ends, no trailing white space, tabs to two spaces, one final newline, nothing inside actions, `<pre>`, `<textarea>`, `<script>` or `<style>`); a test checks that every page renders to the same bytes before and after.

| Rule | What it catches | Example |
|---|---|---|
| `curly` | `if`/`else`/`for` without braces | `if (a) go();` |
| `no-unused-expressions`, `no-nested-ternary` | a ternary or `&&` used as a statement; nested ternaries (a plain `const x = a ? b : c` is fine) | `ok ? show() : hide();` |
| `no-else-return`, `no-lonely-if`, `consistent-return`, `no-useless-return` | needless branches and functions that sometimes return nothing | `if (a) { return 1; } else { return 2; }` |
| `eqeqeq`, `yoda`, `radix` | loose comparison, reversed comparison, `parseInt` without a base | `a == 1`, `parseInt(x)` |
| `no-var`, `prefer-const`, `no-shadow`, `no-undef`, `no-unused-vars`, `no-implicit-globals`, `no-param-reassign`, `no-multi-assign`, `no-return-assign`, `no-sequences` | scope and assignment mistakes | `var x = y = 1;` |
| `max-depth` (4), `no-empty`, `default-case-last` | hard-to-read nesting, empty blocks | five nested `if`s |
| `no-eval`, `no-implied-eval`, `no-new-func`, `no-script-url`, `no-restricted-syntax` | code from strings, string `setTimeout`, inline `style`, `srcdoc` and `on...` attributes | `setTimeout('go()', 1)` |
| `no-restricted-properties` | `innerHTML`, `outerHTML`, `insertAdjacentHTML`, `srcdoc`, `document.write`: server strings must never be parsed as markup | `el.innerHTML = name;` |
| `jsdoc/*` | every named function needs a block with a description, typed `@param`, `@returns`, `@throws`; a `@file` block on every file; valid and defined types | a function without `/** ... */` |

Add a **type** (the JSON shapes of the API) as a `@typedef` in `tools/web/types/api.js`, the one place for them. That file holds comments only and is outside the embedded `static/` directory, so it adds nothing to the binary; the lint config reads its names by itself, so a new `@typedef` can be used right away as `{Endpoint}` or `{Delivery[]}` in any JSDoc block.

**Policy:** do not add `eslint-disable` comments. If one is truly needed, it names the rule and gives a one-line reason (`// eslint-disable-next-line rule -- why`); `--report-unused-disable-directives` fails the lint when it is no longer needed. At the moment there are none.

---

## 3. The web admin, step by step

The web admin is served on the main listener (default `:8080`), or on its own private listener when `admin.listen` is set (for example `127.0.0.1:8081`; see [section 14.7](#147-keeping-the-admin-private)). It needs JavaScript, has five tabs (**Home**, **Endpoints**, **Messages**, **WhatsApp**, **Settings**) and a **Help** link in the header, works on phones, and keeps advanced options behind an **Advanced** section that is closed by default. It is available when `admin.enabled=true` (the default). When it is off, the ingest endpoint, health checks and metrics keep working and every admin route answers 404. With a separate admin listener the public listener answers 404 for every admin page and API route.

### 3.1 Sign in

Open the service URL. `/login` asks for the admin user name and password you configured (`admin.username`, and the password whose hash is in `admin.password_hash`). After `admin.login_attempts_per_min` failed attempts per minute from one address (default 5) further attempts are refused for a short time. The session lasts at most `admin.session_ttl` (12 h) and ends after `admin.idle_timeout` (2 h) without activity.

### 3.2 Create an endpoint (the primary flow)

**Endpoints** lists your endpoints with a status badge each: *Paused*, *Needs pairing* (WhatsApp is not linked), *Waiting for the first alert*, *Last message failed*, or *Working*. Press **New endpoint** and answer three questions:

1. **Name**: anything that helps you recognise it ("Production alerts").
2. **Where do your alerts come from?** *Not sure? Auto-detect* (default), *Grafana*, or *Alertmanager*.
3. **Where should the messages go?** *Telegram* (a bot plus a chat) or *WhatsApp* (a phone number or group; only offered when `whatsapp.enabled=true`).

Next to the chat or number field, **Choose from my chats** (WhatsApp: **Choose a contact or group**) opens a picker with a search box and a **Refresh** button. Each row shows a small label (Group, Contact, Channel, Private chat), the name and a short detail. Picking a row fills the field and shows its name ("Ops team (group)"); the raw id stays editable under **Show the raw id**, and **Or type it yourself** closes the picker without choosing. For Telegram, pick the bot first (the list is the chats that bot has seen; Telegram only reveals chats where someone wrote to the bot recently). For WhatsApp the button reads **Pair your phone first** until the phone is linked. Names are shown as plain text and stay in the browser session only; the endpoint page and the list show the name when it has been seen in this session, otherwise the raw id. The picker reads `GET /api/v1/destinations` (see the API reference).

For Telegram choose an existing bot or **Add a new bot...** and paste the token from @BotFather, then enter the **Chat ID**. **More Telegram options** holds *Message style* (HTML, MarkdownV2, or none), *Topic number*, and *Do not show link previews*. See [section 8](#8-telegram-setup).

The **Advanced** section (closed by default) holds how the sender proves itself (*a secret token* (default), *a username and password*, or *a secret in a custom header*), and *Repeated alerts* (skip repeats, see [section 12](#12-deduplication-and-repeat-suppression)). Press **Create endpoint**.

### 3.3 Copy, paste, test

The next page shows three steps:

1. **Copy the address.** The page has copy buttons for the **Address** and the **Secret**. The secret is shown **only now** (the server keeps only an encrypted copy and the last four characters).
2. **Paste it where the alerts come from.** An inline guide for the chosen source lists the exact steps and a YAML snippet with your address filled in and the placeholder `<SECRET>`; the page substitutes the real secret client-side. The same guide is in [section 5](#5-grafana-setup-guide) and [section 6](#6-alertmanager-setup-guide).
3. **Send a test message.** **Send test message** pushes an example alert through the real pipeline and the real provider. The page tells you when it was delivered, or why it failed.

### 3.4 The endpoint page

Opening an endpoint shows: **Your address** (copy button, secret hint, **Create a new secret**), **How to set up Grafana or Alertmanager**, **Send a test message**, and **Latest messages**. The **Advanced** section contains:

| Section | What you can do |
| --- | --- |
| Name, source and destination | Rename, change source, change destination, change the Telegram bot. Changes apply to requests received afterwards; messages already queued keep the destination they were queued with. |
| Message text | Edit the template with a live preview (pick an example alert or an alert you received earlier), warnings, and a message-length meter. **Use the standard message** goes back to the built-in text. See [section 9](#9-message-templates). |
| Repeated alerts | Skip an identical alert that arrives again soon after the first one. Valid alerts are never rate limited; see [section 14.6](#146-rate-limiting). |
| Muting and rules | **Mute all alerts** for 1 hour, 8 hours, 1 day, 1 week, or until you turn it back on; and an ordered list of rules (add, edit, move up and down, delete). See [section 11](#11-routing-rules-and-muting). |
| Turn off or delete | While an endpoint is off, senders get an error and nothing is delivered; use "Mute all alerts" to pause quietly. |

**Create a new secret** (rotation) makes a new secret and keeps the old one valid for a day, so you can update Grafana or Alertmanager without losing alerts; **Stop the old secret now** ends the grace period at once.

### 3.5 Home and Messages

**Home** is the first page after you sign in. From top to bottom it shows:

1. **One sentence about your setup.** A green *Everything is working*, or an amber *Something needs attention* with the reasons in plain words (a message could not be sent, WhatsApp is not connected, messages are waiting longer than usual, the database is not answering). Each reason has a button that opens the page where you can fix it.
2. **Four big numbers** for the time you pick (*Last 24 hours*, *Last 7 days* or *Last 30 days*; your choice is remembered in this browser): **Alerts received**, **Messages delivered**, **Waiting to send** and **Failed**. Test messages are not counted. The **Failed** card is a link, and turns red when it is not zero.
3. **Latest messages**: the eight newest, with a **See all messages** link.
4. **Your endpoints**: up to five, with name, where alerts come from and go to, and whether each is on or off. On a fresh install this is replaced by a three-step **Get started** card: connect Telegram or WhatsApp, create an endpoint, point Grafana or Alertmanager at it.

The page refreshes itself every 30 seconds while the tab is open and shows when it last did (*Updated 14:32:05*). It stops refreshing while the tab is in the background.

**Messages** is the log of every message, as a table with the **time** (for example *Today 14:32*, *Yesterday 09:05* or *Dec 3, 14:32*, in your own time zone; hover for the exact time with seconds, and the quieter text next to it says how long ago), the **endpoint**, the **message** (open it for the full text and every attempt; a failed one also says in plain words why it failed), the **status** and how many **alerts** it covers. On a phone each row becomes a small card.

- Statuses are **Delivered**, **Sending** (waiting or being sent; retries happen by themselves), **Failed** (gave up; open it to see why and press **Retry**), **Muted** (a mute rule matched) and **Skipped** (a repeat that repeat suppression skipped). The buttons above the table (*All*, *Delivered*, *Waiting*, *Failed*, *Skipped*) and the endpoint list narrow the table down.
- Under the table, **Rows per page** (10, 25, 50 or 100; your choice is remembered in this browser), **Newer** and **Older** buttons, and a line such as *Showing 26 to 50 of 240 messages*. Changing a filter or the page size goes back to the first page. The filters and the page size are part of the address, so you can bookmark or share a view.

A message's detail page shows the rendered message, the destination snapshot, and every attempt. The ingest log (what arrived, which source was detected, the outcome, and the raw payload while it is retained) is available per request.

### 3.6 WhatsApp

The **WhatsApp** page shows the connection badge (*Connected*, *Waiting for scan*, *Needs pairing*, *Not connected*), the linked phone, a live QR code while pairing, and the buttons **Pair phone**, **Re-pair with another phone**, **Log out**, **Reconnect**. A risk note is always shown. Details in [section 10](#10-whatsapp-setup).

### 3.7 Settings and Help

**Settings** has **Telegram bots** (add a bot, **Check bot** (calls Telegram `getMe`), **Replace token**, delete: refused while an endpoint still uses the bot), **Server status** (version, uptime, messages waiting, messages that failed), and **Sign out**. **Help** answers the common questions (chat id, test, lost secret, error messages, status labels).

---

## 4. Configuration reference

### 4.1 Sources and precedence

Configuration is loaded in this order, **later wins**:

> **built-in defaults  <  config file  <  environment variables  <  command-line flags**

- **File.** YAML. Path from `--config <path>`, else `ALERT_RELAY_CONFIG`, else `./config.yaml`. A missing *default* file is fine (defaults plus environment can be complete); a missing file you named explicitly is an error.
- **Environment.** `ALERT_RELAY_` + the dotted key in upper case with `.` replaced by `__` (two underscores). Single underscores belong to the key name: `queue.max_attempts` is `ALERT_RELAY_QUEUE__MAX_ATTEMPTS`. Lists are comma-separated. Booleans accept `true`, `false`, `1`, `0`. Durations use Go syntax (`500ms`, `10s`, `336h`).
- **Map key `crypto.keys`**: one variable per key id, `ALERT_RELAY_CRYPTO__KEYS__<ID>` (the id is lower-cased, so `ALERT_RELAY_CRYPTO__KEYS__K1` defines key `k1`). Ids match `^[a-z0-9]{1,16}$`.
- **Flags.** One flag per non-secret key, exactly `--<dotted.key>` (for example `--queue.max_attempts=5`, `--metrics.enabled`, `--database.driver=postgres`), plus `--config`, `--version`. Secret keys have **no flag** (they would show in the process list): `database.dsn`, `admin.password_hash`, `crypto.keys`, `metrics.token`, `queue.redis.password`.
- **Strict.** An unknown key in the file, an unknown `ALERT_RELAY_*` variable, or an unknown flag is an **error** at startup. The only `ALERT_RELAY_` names that are not configuration keys are `ALERT_RELAY_CONFIG`, `ALERT_RELAY_REQUIRE_PG`, `ALERT_RELAY_REQUIRE_REDIS`, and the `ALERT_RELAY_TEST_*` and `ALERT_RELAY_DEV_*` families. All problems are reported together, each as `path: reason`, never echoing secret values; the exit code is 1.

`alert-relay config check [--config ...]` loads and validates everything and prints the effective configuration as YAML with secrets shown as `[REDACTED]`, then prints non-fatal warnings to stderr. Use it before every deployment.

### 4.2 Cross-field rules

In addition to the ranges in the table:

- `database.driver=postgres` needs a parsable `database.dsn`; `sqlite` needs `database.path` and an empty `database.dsn`. Postgres-only keys (`max_conns`, `min_conns`, `conn_max_lifetime`) must stay at their defaults with SQLite, and SQLite-only keys (`path`, `sqlite.*`) with Postgres. `database.min_conns <= database.max_conns`.
- `admin.enabled=true` requires `admin.username` (1 to 64 characters from `A-Za-z0-9._@-`) and an `admin.password_hash` that is an argon2id PHC string or a bcrypt hash (`$2a$` or `$2b$`, cost 10 or more). `admin.idle_timeout <= admin.session_ttl`. `admin.allowed_origins` items look like `https://host[:port]`.
- The published development hash and key of `deploy/config.dev.yaml` are refused unless `server.listen` (and `metrics.listen` and `admin.listen`, if set) bind loopback addresses only. `admin.cookie_secure=false` is refused when the admin address is https: `server.public_url` while the admin shares the main listener, `admin.public_url` (or the address derived from `admin.listen` and `server.tls`) when it has its own.
- `admin.listen`, when set, is a valid host:port that differs from `server.listen` and `metrics.listen`, and needs `admin.enabled=true`. Startup warns when it is not a loopback address, and when the admin shares a non-loopback `server.listen` (set `admin.listen=127.0.0.1:8081` to keep it private).
- `crypto.keys` needs at least one key; each is base64 (standard or URL alphabet) of exactly 32 bytes; `crypto.active_key_id` must be one of them.
- `server.tls.cert_file` and `key_file` are set together and readable. `server.shutdown_timeout` is 5s to 5m. `server.public_url`, when set, is an absolute http(s) URL without path, query, fragment or user info. `server.trusted_proxies` items are IPs or CIDRs.
- `metrics.listen` must differ from `server.listen`. `metrics.path` starts with `/` and must not collide with `/webhook`, `/api`, `/admin`, `/static`, `/healthz`, `/readyz`. `metrics.token`, when set, has at least 16 characters; `metrics.enabled` on the main listener (empty `metrics.listen`) requires `metrics.token`.
- `queue.lease_duration > queue.send_timeout`; `queue.backoff.max >= queue.backoff.initial`; `queue.max_inline_wait < queue.lease_duration`.
- `queue.driver` is `local` or `redis`. With `redis`, `queue.redis.addr` (`host:port`) is required, `queue.redis.username` needs `queue.redis.password`, `queue.redis.key_prefix` is 1 to 64 printable ASCII characters without spaces, `queue.redis.tls.ca_file` and `queue.redis.tls.server_name` need `queue.redis.tls.enabled=true` (and the CA file must be a readable PEM bundle), and `queue.redis.lease_timeout > queue.lease_duration`. With `local`, every `queue.redis.*` key must stay at its default (an **error**, like `database.path` with Postgres, so a typo cannot silently run the wrong backend). See [13.1](#131-queue-backends).
- `retention.payloads <= retention.requests`.
- `render.timezone` is an IANA name that Go can load (the binary embeds the zone database).
- `telegram.api_base_url` is `https`, or `http` only for loopback hosts.
- `whatsapp.reconnect.max >= whatsapp.reconnect.initial`.
- Warnings (not fatal): `admin.cookie_secure=false`; empty `server.public_url`; `queue.driver=redis` with SQLite (no multi-instance benefit); a non-loopback `queue.redis.addr` without TLS or without a password.

### 4.3 Table of every key

Types: `duration` is a Go duration string; `[]string` is a YAML list or a comma-separated environment or flag value; `secret string` is redacted everywhere and has no flag. The defaults are the exact built-in values (`deploy/config.example.yaml` shows them all in YAML).

| Key | Type | Default | Allowed values and checks | Environment variable | Flag | Description |
| --- | --- | --- | --- | --- | --- | --- |
| `server.listen` | string | `":8080"` | host:port, port 1-65535 | `ALERT_RELAY_SERVER__LISTEN` | `--server.listen` | Main HTTP listener (ingest, admin API, web, health). |
| `server.public_url` | string | `""` | empty or absolute http(s) URL without path, query or fragment | `ALERT_RELAY_SERVER__PUBLIC_URL` | `--server.public_url` | External base URL used for setup snippets, CSRF origin check and cookie `Secure` decision hint. Empty = derive from request `Host`. |
| `server.read_header_timeout` | duration | `"10s"` | 1s-5m | `ALERT_RELAY_SERVER__READ_HEADER_TIMEOUT` | `--server.read_header_timeout` | `http.Server.ReadHeaderTimeout`. |
| `server.read_timeout` | duration | `"30s"` | 1s-10m | `ALERT_RELAY_SERVER__READ_TIMEOUT` | `--server.read_timeout` | `http.Server.ReadTimeout` (body read, applies to ingest). |
| `server.write_timeout` | duration | `"30s"` | 1s-10m | `ALERT_RELAY_SERVER__WRITE_TIMEOUT` | `--server.write_timeout` | `http.Server.WriteTimeout`; the SSE handler clears its own write deadline with `http.ResponseController`. |
| `server.idle_timeout` | duration | `"120s"` | 1s-1h | `ALERT_RELAY_SERVER__IDLE_TIMEOUT` | `--server.idle_timeout` | `http.Server.IdleTimeout`. |
| `server.shutdown_timeout` | duration | `"30s"` | 5s-5m | `ALERT_RELAY_SERVER__SHUTDOWN_TIMEOUT` | `--server.shutdown_timeout` | Total graceful-shutdown budget (HTTP drain + worker drain). |
| `server.trusted_proxies` | []string | `[]` | each item a CIDR or IP; empty = never trust forwarding headers | `ALERT_RELAY_SERVER__TRUSTED_PROXIES` | `--server.trusted_proxies` | Peers whose `X-Forwarded-For` is honoured when determining the client IP. Comma-separated in env/flag. |
| `server.tls.cert_file` | string | `""` | readable file; requires `server.tls.key_file` | `ALERT_RELAY_SERVER__TLS__CERT_FILE` | `--server.tls.cert_file` | Optional built-in TLS termination (reverse proxy is the recommended setup). |
| `server.tls.key_file` | string | `""` | readable file; requires `server.tls.cert_file` | `ALERT_RELAY_SERVER__TLS__KEY_FILE` | `--server.tls.key_file` | See above. |
| `server.hsts` | bool | `false` | only meaningful with TLS or a TLS-terminating proxy | `ALERT_RELAY_SERVER__HSTS` | `--server.hsts` | Send `Strict-Transport-Security` on admin responses. |
| `database.driver` | enum | `"sqlite"` | `postgres` or `sqlite` | `ALERT_RELAY_DATABASE__DRIVER` | `--database.driver` | Storage backend. |
| `database.dsn` | secret string | `""` | required iff driver=postgres; must parse with `pgxpool.ParseConfig` | `ALERT_RELAY_DATABASE__DSN` | none (secret) | Postgres connection string (contains a password, therefore no flag). |
| `database.path` | string | `"./data/alert-relay.db"` | required iff driver=sqlite; parent directory must exist or be creatable | `ALERT_RELAY_DATABASE__PATH` | `--database.path` | SQLite file path. A plain path, never a DSN. |
| `database.migrate` | bool | `true` | - | `ALERT_RELAY_DATABASE__MIGRATE` | `--database.migrate` | Run goose migrations at startup. |
| `database.connect_timeout` | duration | `"10s"` | 1s-2m | `ALERT_RELAY_DATABASE__CONNECT_TIMEOUT` | `--database.connect_timeout` | Timeout for the first connection and ping. |
| `database.max_conns` | int | `20` | 1-200 (postgres only) | `ALERT_RELAY_DATABASE__MAX_CONNS` | `--database.max_conns` | `pgxpool` max connections. Must cover app + whatsmeow + workers. |
| `database.min_conns` | int | `2` | 0-max_conns (postgres only) | `ALERT_RELAY_DATABASE__MIN_CONNS` | `--database.min_conns` | `pgxpool` min connections. |
| `database.conn_max_lifetime` | duration | `"30m"` | 1m-24h (postgres only) | `ALERT_RELAY_DATABASE__CONN_MAX_LIFETIME` | `--database.conn_max_lifetime` | `pgxpool` MaxConnLifetime. |
| `database.sqlite.busy_timeout` | duration | `"5s"` | 100ms-1m (sqlite only) | `ALERT_RELAY_DATABASE__SQLITE__BUSY_TIMEOUT` | `--database.sqlite.busy_timeout` | `busy_timeout` pragma in the DSN. |
| `database.sqlite.read_conns` | int | `4` | 1-32 (sqlite only) | `ALERT_RELAY_DATABASE__SQLITE__READ_CONNS` | `--database.sqlite.read_conns` | Size of the read-only pool. |
| `log.format` | enum | `"text"` | `text` or `json` | `ALERT_RELAY_LOG__FORMAT` | `--log.format` | slog handler. |
| `log.level` | enum | `"info"` | `debug`, `info`, `warn`, `error` | `ALERT_RELAY_LOG__LEVEL` | `--log.level` | Minimum level. |
| `log.output` | string | `"stdout"` | `stdout`, `stderr` or a file path (opened append, 0600) | `ALERT_RELAY_LOG__OUTPUT` | `--log.output` | Log destination. |
| `log.add_source` | bool | `false` | - | `ALERT_RELAY_LOG__ADD_SOURCE` | `--log.add_source` | Add `source` file:line to records. |
| `metrics.enabled` | bool | `false` | - | `ALERT_RELAY_METRICS__ENABLED` | `--metrics.enabled` | Register collectors and serve metrics. When false: no registry, 404. |
| `metrics.path` | string | `"/metrics"` | starts with `/`, no `{}` or spaces; must not collide with `/webhook/`, `/api/`, `/admin`, `/healthz`, `/readyz` | `ALERT_RELAY_METRICS__PATH` | `--metrics.path` | Metrics path. |
| `metrics.listen` | string | `""` | empty or host:port different from server.listen; required if `metrics.enabled` and no `metrics.token` | `ALERT_RELAY_METRICS__LISTEN` | `--metrics.listen` | Separate metrics listener. Empty = serve on the main listener. |
| `metrics.token` | secret string | `""` | >= 16 chars; required when `metrics.enabled` and `metrics.listen` is empty | `ALERT_RELAY_METRICS__TOKEN` | none (secret) | If set, scrapes need `Authorization: Bearer <token>`. |
| `admin.enabled` | bool | `true` | - | `ALERT_RELAY_ADMIN__ENABLED` | `--admin.enabled` | Serve the admin API and web UI. When false only ingest, health and metrics run, and no admin route is registered on any listener. |
| `admin.listen` | string | `""` | empty, or host:port different from `server.listen` and `metrics.listen`; needs `admin.enabled=true` | `ALERT_RELAY_ADMIN__LISTEN` | `--admin.listen` | Serve the admin UI, admin API, login and WhatsApp pairing **only** on this extra listener (for example `127.0.0.1:8081`) and keep them off `server.listen`. Empty = the admin shares the main listener. With `server.tls` set, the admin listener uses the same TLS settings. A non-loopback address logs a warning. |
| `admin.public_url` | string | `""` | empty or an absolute http(s) URL without path, query, fragment or user info | `ALERT_RELAY_ADMIN__PUBLIC_URL` | `--admin.public_url` | The address people type in the browser for the admin when `admin.listen` is set; used for the CSRF origin check and the `admin.cookie_secure` rule. Empty = derived: `http(s)://localhost:<port>` (`https` when `server.tls` is set) for a loopback or wildcard `admin.listen`, or `http(s)://<host>:<port>` for a concrete host. Set it (or add to `admin.allowed_origins`) when the admin is reached through another host name or port, such as an SSH tunnel on a different local port or a reverse proxy. Ignored while `admin.listen` is empty. |
| `admin.username` | string | `""` | required when admin.enabled; 1-64 chars `[A-Za-z0-9._@-]` | `ALERT_RELAY_ADMIN__USERNAME` | `--admin.username` | Admin login name. |
| `admin.password_hash` | secret string | `""` | required when admin.enabled; argon2id PHC string or bcrypt (`$2a$`/`$2b$`, cost >= 10) | `ALERT_RELAY_ADMIN__PASSWORD_HASH` | none (secret) | Create with `alert-relay hash-password`. |
| `admin.session_ttl` | duration | `"12h"` | 5m-30d | `ALERT_RELAY_ADMIN__SESSION_TTL` | `--admin.session_ttl` | Absolute session lifetime. |
| `admin.idle_timeout` | duration | `"2h"` | 1m-session_ttl | `ALERT_RELAY_ADMIN__IDLE_TIMEOUT` | `--admin.idle_timeout` | Idle lifetime (sliding). |
| `admin.cookie_secure` | bool | `true` | false only for plain-HTTP local development (logs a warning; refused with an https `server.public_url`) | `ALERT_RELAY_ADMIN__COOKIE_SECURE` | `--admin.cookie_secure` | `Secure` cookie flag and `__Host-` cookie prefix. |
| `admin.login_attempts_per_min` | int | `5` | 1-1000 | `ALERT_RELAY_ADMIN__LOGIN_ATTEMPTS_PER_MIN` | `--admin.login_attempts_per_min` | Login attempts per client IP per minute (burst = same value). |
| `admin.allowed_origins` | []string | `[]` | each item an origin `scheme://host[:port]` | `ALERT_RELAY_ADMIN__ALLOWED_ORIGINS` | `--admin.allowed_origins` | Extra origins accepted by the CSRF Origin check (default: `server.public_url` and request Host). |
| `crypto.active_key_id` | string | `""` | required; must exist in crypto.keys; `^[a-z0-9]{1,16}$` | `ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID` | `--crypto.active_key_id` | Key used to seal new secrets. |
| `crypto.keys` | map[string]secret | `{}` | each id `^[a-z0-9]{1,16}$`, value base64 (std or url) of exactly 32 bytes; at least the active key | `ALERT_RELAY_CRYPTO__KEYS__<ID>` | none (secret) | AES-256-GCM keys by id. Env: `ALERT_RELAY_CRYPTO__KEYS__<ID>`. |
| `ingest.max_body_bytes` | int | `1048576` | 1024-33554432 | `ALERT_RELAY_INGEST__MAX_BODY_BYTES` | `--ingest.max_body_bytes` | Max request body; larger gets 413. |
| `ingest.max_alerts` | int | `500` | 1-5000 | `ALERT_RELAY_INGEST__MAX_ALERTS` | `--ingest.max_alerts` | Alerts kept per request; the rest are dropped and added to `truncatedAlerts`. |
| `ingest.require_content_type` | bool | `true` | - | `ALERT_RELAY_INGEST__REQUIRE_CONTENT_TYPE` | `--ingest.require_content_type` | Require `application/json` (charset parameter allowed). |
| `ingest.auth_failure_limit_per_min` | int | `30` | 1-10000 | `ALERT_RELAY_INGEST__AUTH_FAILURE_LIMIT_PER_MIN` | `--ingest.auth_failure_limit_per_min` | Failure budget per endpoint and client address per minute for requests that fail authentication or are rejected before authentication succeeded (wrong method, content type, size). Once spent, such requests answer `429` with `Retry-After`; a request with valid credentials is still processed. |
| `ingest.invalid_payload_limit_per_min` | int | `60` | 0-100000 | `ALERT_RELAY_INGEST__INVALID_PAYLOAD_LIMIT_PER_MIN` | `--ingest.invalid_payload_limit_per_min` | Budget per endpoint and client address per minute for authenticated requests whose payload is invalid (400, 413, 415, 422). Once spent, further invalid ones answer `429`; valid alerts are never affected. 0 means unlimited. |
| `ingest.unknown_endpoint_limit_per_min` | int | `60` | 1-10000 | `ALERT_RELAY_INGEST__UNKNOWN_ENDPOINT_LIMIT_PER_MIN` | `--ingest.unknown_endpoint_limit_per_min` | Budget per client address per minute for requests naming a well-formed but unknown, disabled or mismatching endpoint. Once spent, a request for an id that was not recently a live endpoint answers `429` without a database lookup; real endpoints stay reachable. |
| `ingest.replay_window` | duration | `"5m"` | 10s-1h | `ALERT_RELAY_INGEST__REPLAY_WINDOW` | `--ingest.replay_window` | Default max clock skew for HMAC timestamps. |
| `ingest.endpoint_cache_ttl` | duration | `"15s"` | 0-5m | `ALERT_RELAY_INGEST__ENDPOINT_CACHE_TTL` | `--ingest.endpoint_cache_ttl` | In-memory cache of endpoint + decrypted secrets (0 disables). Rotation/edits invalidate locally; other instances see changes after the TTL. |
| `ingest.store_payloads` | bool | `true` | - | `ALERT_RELAY_INGEST__STORE_PAYLOADS` | `--ingest.store_payloads` | Store raw request bodies in the request log (purged after retention.payloads). |
| `render.timeout` | duration | `"500ms"` | 10ms-10s | `ALERT_RELAY_RENDER__TIMEOUT` | `--render.timeout` | Template execution deadline per render call. |
| `render.max_template_bytes` | int | `16384` | 256-262144 | `ALERT_RELAY_RENDER__MAX_TEMPLATE_BYTES` | `--render.max_template_bytes` | Max template source size. |
| `render.max_output_bytes` | int | `65536` | 1024-1048576 | `ALERT_RELAY_RENDER__MAX_OUTPUT_BYTES` | `--render.max_output_bytes` | Hard cap on raw render output before fitting. |
| `render.max_steps` | int | `200000` | 1000-10000000 | `ALERT_RELAY_RENDER__MAX_STEPS` | `--render.max_steps` | Step budget: every loop iteration and branch body consumes one step; exceeding it aborts the render (CPU bound independent of wall clock). |
| `render.max_concurrency` | int | `8` | 1-256 | `ALERT_RELAY_RENDER__MAX_CONCURRENCY` | `--render.max_concurrency` | Concurrent renders (abandoned timed-out renders count until they finish). |
| `render.timezone` | string | `"UTC"` | IANA name loadable by `time.LoadLocation` | `ALERT_RELAY_RENDER__TIMEZONE` | `--render.timezone` | Default zone for date helpers. |
| `render.emoji` | bool | `true` | - | `ALERT_RELAY_RENDER__EMOJI` | `--render.emoji` | When false the emoji helpers return empty strings. |
| `queue.driver` | string | `"local"` | `local` or `redis` | `ALERT_RELAY_QUEUE__DRIVER` | `--queue.driver` | Queue backend. `local`: in-process workers poll the database outbox (no extra infrastructure). `redis`: Redis is the dispatch transport across instances (a due-time sorted set of delivery ids); the SQL database stays the source of truth. See section 9.9. |
| `queue.workers` | int | `4` | 1-64 | `ALERT_RELAY_QUEUE__WORKERS` | `--queue.workers` | Delivery worker goroutines. |
| `queue.poll_interval` | duration | `"500ms"` | 50ms-1m | `ALERT_RELAY_QUEUE__POLL_INTERVAL` | `--queue.poll_interval` | Claim loop poll interval (an enqueue also wakes it). |
| `queue.claim_batch` | int | `10` | 1-200 | `ALERT_RELAY_QUEUE__CLAIM_BATCH` | `--queue.claim_batch` | Rows claimed per poll. |
| `queue.lease_duration` | duration | `"2m"` | > queue.send_timeout, 10s-1h | `ALERT_RELAY_QUEUE__LEASE_DURATION` | `--queue.lease_duration` | Lease length; expired leases are reclaimed. |
| `queue.send_timeout` | duration | `"60s"` | 1s-10m | `ALERT_RELAY_QUEUE__SEND_TIMEOUT` | `--queue.send_timeout` | Context deadline for one `Provider.Send`. |
| `queue.max_attempts` | int | `12` | 1-50 | `ALERT_RELAY_QUEUE__MAX_ATTEMPTS` | `--queue.max_attempts` | Counted failures before dead-lettering. |
| `queue.backoff.initial` | duration | `"10s"` | 100ms-1h | `ALERT_RELAY_QUEUE__BACKOFF__INITIAL` | `--queue.backoff.initial` | First retry delay. |
| `queue.backoff.max` | duration | `"15m"` | >= initial, <= 24h | `ALERT_RELAY_QUEUE__BACKOFF__MAX` | `--queue.backoff.max` | Maximum retry delay. |
| `queue.backoff.multiplier` | float | `2.0` | 1.1-10 | `ALERT_RELAY_QUEUE__BACKOFF__MULTIPLIER` | `--queue.backoff.multiplier` | Growth factor. |
| `queue.backoff.jitter` | float | `0.2` | 0-1 | `ALERT_RELAY_QUEUE__BACKOFF__JITTER` | `--queue.backoff.jitter` | Randomization factor (backoff `RandomizationFactor`). |
| `queue.max_age` | duration | `"6h"` | 1m-30d | `ALERT_RELAY_QUEUE__MAX_AGE` | `--queue.max_age` | A delivery older than this is dead-lettered as `expired`, also while deferred. |
| `queue.max_depth` | int | `5000` | 10-10000000 | `ALERT_RELAY_QUEUE__MAX_DEPTH` | `--queue.max_depth` | pending+leased rows at which ingest answers 503. |
| `queue.retry_after` | duration | `"30s"` | 1s-1h | `ALERT_RELAY_QUEUE__RETRY_AFTER` | `--queue.retry_after` | `Retry-After` sent with backpressure 503s. |
| `queue.max_inline_wait` | duration | `"2s"` | 0-30s | `ALERT_RELAY_QUEUE__MAX_INLINE_WAIT` | `--queue.max_inline_wait` | Longest a worker waits for a rate-limit token; beyond that the row is deferred. |
| `queue.redis.addr` | string | `""` | required iff `queue.driver=redis`; `host:port` | `ALERT_RELAY_QUEUE__REDIS__ADDR` | `--queue.redis.addr` | Redis address. Applies to `queue.driver=redis` only (must stay at its default with `local`). |
| `queue.redis.username` | string | `""` | needs `queue.redis.password` | `ALERT_RELAY_QUEUE__REDIS__USERNAME` | `--queue.redis.username` | Optional Redis ACL user. Redis only. |
| `queue.redis.password` | secret string | `""` | - | `ALERT_RELAY_QUEUE__REDIS__PASSWORD` | none (secret) | Redis password (secret: environment or file only, redacted everywhere, no flag). Redis only. |
| `queue.redis.db` | int | `0` | 0-255 | `ALERT_RELAY_QUEUE__REDIS__DB` | `--queue.redis.db` | Redis database number. Redis only. |
| `queue.redis.tls.enabled` | bool | `false` | - | `ALERT_RELAY_QUEUE__REDIS__TLS__ENABLED` | `--queue.redis.tls.enabled` | Use TLS (1.2 or newer) towards Redis. Redis only. |
| `queue.redis.tls.ca_file` | string | `""` | readable PEM bundle; requires `queue.redis.tls.enabled` | `ALERT_RELAY_QUEUE__REDIS__TLS__CA_FILE` | `--queue.redis.tls.ca_file` | CA bundle to verify the Redis certificate (default: the system roots). Redis only. |
| `queue.redis.tls.server_name` | string | `""` | requires `queue.redis.tls.enabled` | `ALERT_RELAY_QUEUE__REDIS__TLS__SERVER_NAME` | `--queue.redis.tls.server_name` | Server name for certificate verification (default: the host of `queue.redis.addr`). Redis only. |
| `queue.redis.key_prefix` | string | `"alert-relay:"` | 1-64 printable ASCII, no spaces | `ALERT_RELAY_QUEUE__REDIS__KEY_PREFIX` | `--queue.redis.key_prefix` | Prefix of every Redis key (`<prefix>due`). Instances that share a prefix share one queue. Redis only. |
| `queue.redis.dial_timeout` | duration | `"2s"` | 100ms-1m | `ALERT_RELAY_QUEUE__REDIS__DIAL_TIMEOUT` | `--queue.redis.dial_timeout` | Connect timeout. Redis only. |
| `queue.redis.read_timeout` | duration | `"2s"` | 100ms-1m | `ALERT_RELAY_QUEUE__REDIS__READ_TIMEOUT` | `--queue.redis.read_timeout` | Socket read timeout. Redis only. |
| `queue.redis.write_timeout` | duration | `"2s"` | 100ms-1m | `ALERT_RELAY_QUEUE__REDIS__WRITE_TIMEOUT` | `--queue.redis.write_timeout` | Socket write timeout. Redis only. |
| `queue.redis.reconcile_interval` | duration | `"5s"` | 1s-5m | `ALERT_RELAY_QUEUE__REDIS__RECONCILE_INTERVAL` | `--queue.redis.reconcile_interval` | How often due database rows that Redis does not know are announced again (a flushed or lost Redis loses nothing). Redis only. |
| `queue.redis.lease_timeout` | duration | `"3m"` | 10s-1h, > queue.lease_duration | `ALERT_RELAY_QUEUE__REDIS__LEASE_TIMEOUT` | `--queue.redis.lease_timeout` | Visibility timeout of an id taken from Redis; it reappears after it unless acknowledged or rescheduled. Redis only. |
| `dedupe.idempotency_window` | duration | `"2m"` | 10s-1h | `ALERT_RELAY_DEDUPE__IDEMPOTENCY_WINDOW` | `--dedupe.idempotency_window` | Retry-idempotency window (always on). |
| `dedupe.default_repeat_window` | duration | `"4h"` | 1m-30d | `ALERT_RELAY_DEDUPE__DEFAULT_REPEAT_WINDOW` | `--dedupe.default_repeat_window` | Value the UI/API proposes when an admin enables repeat suppression (per-endpoint setting; off by default). |
| `retention.deliveries` | duration | `"336h"` | 1h-8760h | `ALERT_RELAY_RETENTION__DELIVERIES` | `--retention.deliveries` | Terminal deliveries (and attempts) are deleted after this. |
| `retention.requests` | duration | `"336h"` | 1h-8760h | `ALERT_RELAY_RETENTION__REQUESTS` | `--retention.requests` | Request-log rows are deleted after this. |
| `retention.payloads` | duration | `"72h"` | 1h-retention.requests | `ALERT_RELAY_RETENTION__PAYLOADS` | `--retention.payloads` | Raw payloads are NULLed after this. |
| `retention.cleanup_interval` | duration | `"15m"` | 1m-24h | `ALERT_RELAY_RETENTION__CLEANUP_INTERVAL` | `--retention.cleanup_interval` | Maintenance job period. |
| `retention.batch_size` | int | `1000` | 100-10000 | `ALERT_RELAY_RETENTION__BATCH_SIZE` | `--retention.batch_size` | Rows per purge statement (keeps the SQLite write lock short). |
| `ratelimits.telegram.bot_per_sec` | float | `25` | 1-30 | `ALERT_RELAY_RATELIMITS__TELEGRAM__BOT_PER_SEC` | `--ratelimits.telegram.bot_per_sec` | Per-bot global send rate. |
| `ratelimits.telegram.chat_per_sec` | float | `1` | 0.1-5 | `ALERT_RELAY_RATELIMITS__TELEGRAM__CHAT_PER_SEC` | `--ratelimits.telegram.chat_per_sec` | Per-chat send rate. |
| `ratelimits.telegram.chat_burst` | int | `3` | 1-10 | `ALERT_RELAY_RATELIMITS__TELEGRAM__CHAT_BURST` | `--ratelimits.telegram.chat_burst` | Per-chat burst. |
| `ratelimits.telegram.group_per_min` | int | `20` | 1-60 | `ALERT_RELAY_RATELIMITS__TELEGRAM__GROUP_PER_MIN` | `--ratelimits.telegram.group_per_min` | Per-group (negative chat id) rate. |
| `ratelimits.telegram.group_burst` | int | `5` | 1-20 | `ALERT_RELAY_RATELIMITS__TELEGRAM__GROUP_BURST` | `--ratelimits.telegram.group_burst` | Per-group burst. |
| `ratelimits.whatsapp.min_interval` | duration | `"4s"` | 1s-5m | `ALERT_RELAY_RATELIMITS__WHATSAPP__MIN_INTERVAL` | `--ratelimits.whatsapp.min_interval` | UNVERIFIED conservative default: minimum spacing between sends of the session. |
| `ratelimits.whatsapp.jitter` | duration | `"2s"` | 0-1m | `ALERT_RELAY_RATELIMITS__WHATSAPP__JITTER` | `--ratelimits.whatsapp.jitter` | UNVERIFIED conservative default: random extra delay in [0, jitter) per send. |
| `ratelimits.whatsapp.per_minute` | int | `10` | 1-120 | `ALERT_RELAY_RATELIMITS__WHATSAPP__PER_MINUTE` | `--ratelimits.whatsapp.per_minute` | UNVERIFIED conservative default: sends per minute. |
| `ratelimits.whatsapp.daily_cap` | int | `500` | 10-100000 | `ALERT_RELAY_RATELIMITS__WHATSAPP__DAILY_CAP` | `--ratelimits.whatsapp.daily_cap` | UNVERIFIED conservative default: sends per rolling day (token bucket, burst 20). |
| `telegram.enabled` | bool | `true` | - | `ALERT_RELAY_TELEGRAM__ENABLED` | `--telegram.enabled` | Register the Telegram provider. |
| `telegram.api_base_url` | string | `"https://api.telegram.org"` | https URL; http allowed only for loopback hosts (tests, local Bot API server) | `ALERT_RELAY_TELEGRAM__API_BASE_URL` | `--telegram.api_base_url` | Fixed outbound base URL. Never user-controlled (SSRF stance). |
| `telegram.http_timeout` | duration | `"15s"` | 1s-2m | `ALERT_RELAY_TELEGRAM__HTTP_TIMEOUT` | `--telegram.http_timeout` | HTTP client timeout for Bot API calls. |
| `telegram.max_message_length` | int | `4000` | 100-4096 | `ALERT_RELAY_TELEGRAM__MAX_MESSAGE_LENGTH` | `--telegram.max_message_length` | Visible-length budget (hard API limit 4096). |
| `whatsapp.enabled` | bool | `false` | - | `ALERT_RELAY_WHATSAPP__ENABLED` | `--whatsapp.enabled` | Start the WhatsApp provider; endpoints targeting it are rejected on save when false. |
| `whatsapp.pairing.terminal` | bool | `false` | - | `ALERT_RELAY_WHATSAPP__PAIRING__TERMINAL` | `--whatsapp.pairing.terminal` | Render the pairing QR in the terminal when unpaired and stdout is a TTY. |
| `whatsapp.pairing.timeout` | duration | `"3m"` | 30s-10m | `ALERT_RELAY_WHATSAPP__PAIRING__TIMEOUT` | `--whatsapp.pairing.timeout` | Max duration of one pairing session. |
| `whatsapp.max_message_length` | int | `4096` | 100-65536 | `ALERT_RELAY_WHATSAPP__MAX_MESSAGE_LENGTH` | `--whatsapp.max_message_length` | Visible-length budget (UNVERIFIED limit; conservative). |
| `whatsapp.send_timeout` | duration | `"30s"` | 1s-75s | `ALERT_RELAY_WHATSAPP__SEND_TIMEOUT` | `--whatsapp.send_timeout` | whatsmeow `SendRequestExtra.Timeout`. |
| `whatsapp.device_name` | string | `"Alert Relay"` | 1-32 characters, no control characters | `ALERT_RELAY_WHATSAPP__DEVICE_NAME` | `--whatsapp.device_name` | The name WhatsApp shows under Linked devices on the phone. It is read when the phone is paired, so after changing it, log out and pair again to see the new name. |
| `whatsapp.reconnect.initial` | duration | `"5s"` | 1s-5m | `ALERT_RELAY_WHATSAPP__RECONNECT__INITIAL` | `--whatsapp.reconnect.initial` | Supervisor backoff start (permanent-class events and failed initial connects). |
| `whatsapp.reconnect.max` | duration | `"5m"` | >= initial, <= 1h | `ALERT_RELAY_WHATSAPP__RECONNECT__MAX` | `--whatsapp.reconnect.max` | Supervisor backoff cap. |
| `whatsapp.single_instance_lock` | bool | `true` | effective only with postgres | `ALERT_RELAY_WHATSAPP__SINGLE_INSTANCE_LOCK` | `--whatsapp.single_instance_lock` | Hold a Postgres advisory lock so only one instance runs the WhatsApp client. |
| `whatsapp.log_level` | enum | `"warn"` | `debug`, `info`, `warn`, `error` | `ALERT_RELAY_WHATSAPP__LOG_LEVEL` | `--whatsapp.log_level` | Level of the whatsmeow logger adapter (kept at warn: debug can be verbose). |

### 4.4 Example file

`deploy/config.example.yaml` is the complete, commented reference file. A minimal production-style file (secrets stay in the environment):

```yaml
server:
  listen: ":8080"
  public_url: "https://relay.example.com"
  trusted_proxies: ["10.0.0.0/8"]       # your reverse proxy
database:
  driver: sqlite
  path: /var/lib/alert-relay/alert-relay.db
log:
  format: json
metrics:
  enabled: true
  listen: "127.0.0.1:9090"              # separate listener for Prometheus
admin:
  username: admin                        # password_hash comes from ALERT_RELAY_ADMIN__PASSWORD_HASH
crypto:
  active_key_id: k1                      # the key comes from ALERT_RELAY_CRYPTO__KEYS__K1
whatsapp:
  enabled: false
```

---

## 5. Grafana setup guide

Applies to Grafana **unified alerting** (webhook contact point). The legacy dashboard alerting of Grafana 10.x and earlier is also parsed (single alert per request).

### 5.1 Create the endpoint

In the web admin create an endpoint with source **Grafana** (or **Auto-detect**) and copy the **Address** and **Secret**. The address looks like `https://relay.example.com/webhook/telegram/<endpoint id>` (the path segment after `/webhook/` is the destination service, `telegram` or `whatsapp`, and must match the endpoint).

### 5.2 Create the contact point (UI)

1. In Grafana open **Alerting > Contact points > Add contact point**.
2. **Integration:** *Webhook*. **URL:** the address you copied. Leave the HTTP method on POST.
3. Open **Optional Webhook settings** and enter the credentials that match the endpoint's authentication:

| Endpoint authentication | Grafana setting |
| --- | --- |
| A secret token (bearer, the default) | **Authorization Header:** Scheme `Bearer`, Credentials `<secret>` |
| A username and password (basic) | **HTTP Basic Authentication:** Username and Password `<secret>` |
| A secret in a custom header | **Extra Headers** (Grafana 12.0 or later): header name as configured, value `<secret>`. Grafana rejects `Authorization`, `Host`, `Cookie`, `User-Agent` and other restricted names, so use a custom name such as `X-Alert-Token`. |
| HMAC (API only, Grafana 12.0 or later) | **HMAC Signature:** Secret `<secret>`, Header `X-Grafana-Alerting-Signature` (or your name), and a **Timestamp Header** for replay protection |

4. Press **Test** to send a test notification. It arrives like a real alert, so it appears in the chat. Then **Save contact point**.
5. Add the contact point to a **notification policy** (Alerting > Notification policies), otherwise no alert reaches it.

Optional: **Max alerts** on the contact point limits alerts per notification; Alert Relay shows "and N more alerts" for the rest.

### 5.3 Provisioning file

The setup guide of the endpoint generates this file with your address. For file provisioning, credentials sit under `settings` (Grafana encrypts them on import):

```yaml
apiVersion: 1
contactPoints:
  - orgId: 1
    name: alert-relay
    receivers:
      - uid: alert-relay-webhook
        type: webhook
        settings:
          url: 'https://relay.example.com/webhook/telegram/<endpoint id>'
          httpMethod: POST
          authorization_scheme: Bearer
          authorization_credentials: '<SECRET>'
```

The per-mode keys are: bearer `authorization_scheme` and `authorization_credentials`; basic `username` and `password`; custom header `headers: { "X-Alert-Token": "<SECRET>" }`; HMAC `hmacConfig: { secret, header, timestampHeader }`. Basic authentication and an Authorization header cannot be combined in Grafana.

**Tags (optional).** To label everything a contact point sends, append args to its URL (`https://relay.example.com/webhook/telegram/<ID>?env=prod&team=db`) or add custom headers `X-Alert-Relay-Tag-Env: prod` in `settings.headers`. Grafana posts `application/json` as always; see [Tags](#11a-tags).

### 5.4 HMAC (Grafana only)

HMAC is not offered in the web form; create the endpoint through the [API](#16-api-reference-summary) with `"source": "grafana"` and `"auth": {"mode": "hmac", "timestamp_header": "X-Ts"}` (optional `signature_header`, default `X-Grafana-Alerting-Signature`, and `replay_window_seconds` 10 to 3600). The relay verifies `HMAC-SHA256(secret, "<timestamp>:<raw body>")` (or just the raw body without a timestamp header), lower-case hex with no prefix, in constant time, **before parsing the body**. With a timestamp header, requests older or newer than the replay window (default `ingest.replay_window`, 5 minutes) are rejected. Without a timestamp header there is no replay protection (that is Grafana's design); setting one is recommended. `hmac` is rejected for Alertmanager and for `auto` endpoints.

### 5.5 What Grafana receives

| Result | Status | Meaning |
| --- | --- | --- |
| Accepted | `202` | `{"status":"accepted","request_id":"...","deliveries":N}` |
| Identical retry | `200` | `{"status":"duplicate",...}` |
| Everything muted or suppressed | `200` | `{"status":"muted"}` or `"suppressed"` |
| Wrong secret | `401` | Fix the credentials |
| Wrong URL, endpoint off | `404` | Same body for unknown id, disabled endpoint, wrong service |
| Overloaded | `503` | `Retry-After` is set; see [section 13](#13-queue-retries-dead-letters-and-backpressure) |

Grafana treats any non-2xx answer as a failed notification. How and when Grafana retries a failed webhook notification was not verified for this guide; check your Grafana version's documentation.

---

## 6. Alertmanager setup guide

### 6.1 Create the endpoint

Create an endpoint with source **Alertmanager** (or **Auto-detect**), copy the **Address** and **Secret**.

### 6.2 `alertmanager.yml`

The endpoint's setup guide generates this for you. Merge it into your existing configuration:

```yaml
receivers:
  - name: alert-relay
    webhook_configs:
      - url: 'https://relay.example.com/webhook/telegram/<endpoint id>'
        send_resolved: true
        max_alerts: 0
        http_config:
          authorization:
            type: Bearer
            credentials: '<SECRET>'
route:
  receiver: alert-relay
  group_by: ['alertname']
```

Authentication variants of `http_config`:

| Endpoint authentication | `http_config` |
| --- | --- |
| Bearer (default) | `authorization: { type: Bearer, credentials: '<SECRET>' }` |
| Basic | `basic_auth: { username: '<username>', password: '<SECRET>' }` |
| Custom header | `http_headers: { 'X-Alert-Token': { secrets: ['<SECRET>'] } }` |

Alertmanager cannot sign requests: there is **no HMAC** option for it.

Then validate and reload:

```bash
amtool check-config alertmanager.yml
curl -X POST http://alertmanager:9093/-/reload      # or send SIGHUP
```

Recommendations:

- `send_resolved: true` (the default) gives you "resolved" messages.
- `max_alerts: 0` sends every alert of a group; a positive number truncates, and Alert Relay reports the remainder as "and N more".
- Use Alertmanager's `group_by`, `group_wait`, `group_interval` and `repeat_interval` to control volume. Alert Relay's retry-idempotency window (`dedupe.idempotency_window`, default 2 minutes) should stay below your smallest `group_interval`.
- **Tags (optional).** Put args on the receiver `url` (`url: 'https://relay.example.com/webhook/telegram/<ID>?env=prod&team=db'`) to label everything that receiver sends; see [Tags](#11a-tags). Do not put the secret in the URL: it travels in `http_config`.

### 6.3 What Alertmanager does with the answer

| Answer | Alertmanager behaviour |
| --- | --- |
| `2xx` | Success. |
| `5xx` or a network error (**including the relay's `503` backpressure**) | **Retried** with backoff within the notification flush. |
| Any other non-2xx (`400`, `401`, `404`, `413`, `415`, `422`, `429`) | **Unrecoverable: that notification is dropped.** |

So a wrong secret (`401`) or a body that is not an alert (`422`, for example a custom `payload` template) **silently loses that notification** until the next `group_interval` or `repeat_interval`. Test with the web admin's test button and with `amtool`/a real alert after every change. That is also why the relay answers overload with `503` (retried) instead of `429` (dropped).

---

## 7. Source auto-detect

Endpoints with source **Auto-detect** decide per request from the body shape (and two headers as hints). An **explicit source always wins** and no detection runs.

| Signal | Points |
| --- | --- |
| Grafana: `orgId` is a number, `state` is `alerting` or `ok`, and `title` or `message` present | +60 |
| Grafana: an alert carries `silenceURL`, `dashboardURL`, `panelURL`, `valueString`, `values`, `ruleUID` or `imageURL` | +50 |
| Grafana: `version` is `"1"` and `alerts` is an array | +10 |
| Grafana: `User-Agent` is `Grafana`; header `X-Grafana-Alerting-Signature` present | +25; +15 |
| Grafana legacy shape (no `alerts`, numeric `ruleId`, and `evalMatches` or `ruleName`) | 90 |
| Alertmanager: `version` is `"4"` | +50 |
| Alertmanager: `notification_reason` or `routeLabels` present | +50 |
| Alertmanager: `User-Agent` starts with `Alertmanager/` | +30 |

A source is a candidate at 50 points or more. The best candidate wins unless the runner-up is within 20 points (outcome `ambiguous`). With no candidate the Alertmanager-compatible parser is tried (outcome `fallback`). The outcome is stored per request, visible in the ingest log, and counted in `alertrelay_source_detection_total{outcome=...}`. Detection is by **shape**, never by labels: Grafana alerts forwarded to an external Alertmanager arrive as Alertmanager payloads and are handled as such.

Bodies that are not JSON get `400`; valid JSON that matches no alert shape (for example a custom `payload` template in Grafana 12 or Alertmanager 0.32+) gets `422` and is logged (outcome `unrecognized`). Custom payload templates are not supported; keep the sender's default JSON.

Other parsing rules: unknown fields are ignored; Alertmanager's zero `endsAt` (`0001-01-01T00:00:00Z`) on firing alerts is treated as "not ended"; more than `ingest.max_alerts` (500) alerts per request are cut and counted as truncated; a missing per-alert status is derived from `endsAt`.

---

## 8. Telegram setup

1. **Create a bot.** In Telegram message **@BotFather**, send `/newbot`, follow the questions, and copy the token (it looks like `123456789:AA...`).
2. **Add the bot to the chat** where alerts should appear: a group, a supergroup, or a channel (make the bot an administrator in a channel). Send any message in the chat.
3. **Find the chat ID.** Open `https://api.telegram.org/bot<token>/getUpdates` in a browser and look for `"chat":{"id":...`. Group and channel ids are negative, for example `-1001234567890`. A public channel can be given as `@channelname`. (Treat the token like a password; do not paste that URL anywhere public.)
4. **Add the bot to Alert Relay.** Either paste the token while creating an endpoint, or add it in **Settings > Telegram bots** and use **Check bot**. The token is stored AES-256-GCM encrypted and never logged.
5. **Create the endpoint** with that bot and chat id, then **Send test message**.

Destination fields (API names in brackets): *Chat ID* (`chat_id`, number or string), *Message style* (`parse_mode`: `HTML` default, `MarkdownV2`, or `none`), *Topic number* (`thread_id`: the forum topic of a supergroup with topics; leave empty otherwise), *Do not show link previews* (`disable_web_page_preview`).

Behaviour worth knowing:

- Text is escaped automatically for the chosen style, so `<`, `*`, `_` in alert data cannot break the message. If Telegram still answers "can't parse entities", the relay retries **once** as plain text.
- Messages are kept under `telegram.max_message_length` (4000; Telegram's hard limit is 4096) by summarising ("and N more alerts"), not by splitting.
- Sending is rate limited per bot (25 per second), per chat (1 per second, burst 3) and per group (20 per minute, burst 5); a Telegram `429 retry_after` is honoured without using up a retry. A chat that was migrated to a supergroup is followed automatically and the endpoint's chat id is updated.
- A revoked token or a removed bot produces `telegram 401: Unauthorized` or `403` and the message is dead-lettered as a permanent failure. Replace the token under **Settings** (**Replace token**).
- The only outbound address is `telegram.api_base_url` (default `https://api.telegram.org`). It cannot be set through the admin.

---

## 9. Message templates

Every endpoint (and every rule) can have its own template. **Leave it empty to use the built-in message**, which is already a good one: a header with the status, then per alert the name, severity, summary, description, instance, start and end time, and a link.

### 9.1 Language

Templates are Go [`text/template`](https://pkg.go.dev/text/template) text (no `html/template`, no sprig). The text is executed in a **sandbox**:

- Allowed: output (`{{ .Title }}`), `if` / `else if` / `else`, `with`, `range` (at most 3 nested), variables (`$x := ...`), pipelines (`{{ .Annotations.summary | oneline | truncate 200 }}`), comments, and the functions below plus the standard comparison and logic builtins (`eq`, `ne`, `lt`, `le`, `gt`, `ge`, `and`, `or`, `not`, `len`, `index`).
- Forbidden: `define`, `template`, `block`, `call`, more than 2000 nodes, and any function that is not listed. There is no file, network, environment or process access.
- Limits: source at most `render.max_template_bytes` (16 KiB); execution at most `render.timeout` (500 ms) and `render.max_steps` (200000 loop and branch steps); output at most `render.max_output_bytes` (64 KiB); `render.max_concurrency` renders at a time.
- **Automatic escaping.** Everything printed with `{{ ... }}` is escaped for the destination dialect. Only text you type outside `{{ }}` and the result of the markup helpers (`bold`, `italic`, `code`, `pre`, `link`, `raw`) is passed through unchanged. Printing a map, list or struct directly (`{{ .Labels }}`) is an error; print fields or use `sorted`.
- If a saved template ever fails at run time (for example it times out), the relay sends a plain built-in message instead and marks the failure, so an alert is never lost to a template bug (`alertrelay_render_events_total{event="fallback_template"}`).

Saving validates the template (parse, forbidden constructs, and a dry run against two example alerts) and rejects errors with a line number. Warnings that do not block saving: `no_more_ref` (the template never prints `.More`, so a footer is added when alerts are hidden), `nesting_deep`, `raw_on_data`, `unused_compact`.

### 9.2 Data model

The root `.` is:

| Field | Type | Meaning |
| --- | --- | --- |
| `.Source` | string | `grafana` or `alertmanager` |
| `.Format` | string | `grafana-unified`, `grafana-legacy`, `alertmanager-v4`, `generic-am` |
| `.Status` | string | `firing` if any alert of this message fires, else `resolved` |
| `.Title` | string | Grafana's title, or a computed one like `[FIRING:2] HighCPU` (also when a rule splits the group) |
| `.Message`, `.State` | string | Grafana's message and state (`alerting`, `ok`); empty for Alertmanager |
| `.Receiver`, `.GroupKey`, `.ExternalURL`, `.Version` | string | From the sender |
| `.NotificationReason` | string | Alertmanager 0.32+ (`first notification`, `repeat interval elapsed`, ...) |
| `.OrgID` | int | Grafana organisation id |
| `.GroupLabels`, `.CommonLabels`, `.CommonAnnotations`, `.RouteLabels` | map of string | As sent (recomputed when a rule splits a group) |
| `.Tags` | map of string | The [tags](#11a-tags) of this request (endpoint defaults, URL args, `X-Alert-Relay-Tag-*` headers): `{{ .Tags.env }}`. A missing tag is an empty string, like a missing label. Escaped for the message style exactly like label values; empty map when there are none |
| `.Counts` | struct | `.Counts.Firing`, `.Counts.Resolved`, `.Counts.Total` (over all alerts of the message) |
| `.Alerts` | list | The alerts shown, firing first, then by severity (critical, error, warning, info) |
| `.Firing`, `.Resolved` | list | The shown alerts with that status |
| `.Hidden`, `.Truncated`, `.More` | int | Alerts hidden by length fitting; dropped by the sender or by `ingest.max_alerts`; and their sum |
| `.Compact` | bool | True in the compact length-fitting pass (drop optional sections) |
| `.Endpoint.ID`, `.Endpoint.Name` | string | The endpoint |
| `.Now`, `.NowUnix`, `.Timezone` | string, int, string | Render time (RFC 3339 UTC), unix seconds, effective zone name |

Each alert in `.Alerts`, `.Firing`, `.Resolved`:

| Field | Meaning |
| --- | --- |
| `.Index` | 1-based position |
| `.Status` | `firing` or `resolved` |
| `.Name` | `alertname` label, else `summary` annotation, else `alert` |
| `.Labels`, `.Annotations` | maps; `{{ .Labels.severity }}` and `{{ index .Labels "my-label" }}` (or `label .Labels "my-label"`) read a value; a missing key is an empty string |
| `.StartsAt`, `.EndsAt` | RFC 3339 UTC strings (`""` when unknown or not ended) |
| `.StartsAtUnix`, `.EndsAtUnix` | unix seconds (0 when unknown or not ended) |
| `.Ended` | true if the alert has an end time |
| `.DurationSeconds` | ended: end minus start; firing: now minus start |
| `.GeneratorURL`, `.Fingerprint` | from the sender |
| `.SilenceURL`, `.DashboardURL`, `.PanelURL`, `.ImageURL`, `.ValueString`, `.RuleUID`, `.Values` | Grafana only (`.Values` is a map of string to number); empty for Alertmanager |

At most 200 alerts are exposed to one render pass. `.Alerts` can be empty in the length-fitting passes, so do not use `index .Alerts 0`; use `range`.

### 9.3 Functions

Arguments follow Go-template pipeline order: **the value being transformed comes last**, so `.Title | truncate 40` is `truncate 40 .Title`.

| Group | Function | Result |
| --- | --- | --- |
| Text | `upper s`, `lower s`, `capitalize s` | case changes |
| | `trim s`, `trimPrefix prefix s`, `trimSuffix suffix s` | trimming |
| | `replace old new s` | replace all (input capped at 64 KiB) |
| | `truncate n s` | at most `n` characters (1 to 4096); the last kept character becomes `…` when cut |
| | `oneline s` | collapse all whitespace and newlines to single spaces |
| | `contains sub s`, `hasPrefix prefix s`, `hasSuffix suffix s` | tests |
| | `join sep list`, `split sep s` | at most 1000 items |
| | `default fallback v`, `coalesce a b c ...` | first non-empty value |
| | `optional prefix suffix v` | `prefix+v+suffix`, or nothing when `v` is blank |
| Maps | `label m key`, `labelOr m key fallback`, `hasLabel m key` | label access (`hasLabel` is false for an empty value) |
| | `keys m`, `sorted m` | sorted key list; sorted list of `.Key` / `.Value` pairs |
| | `omit m key...`, `pick m key...` | filtered copy of a map |
| | `limit n list` | first `n` items of a list |
| Numbers | `add a b`, `sub a b`, `plural n "one" "many"` | arithmetic on integers; singular or plural word |
| | `printf format args...` | restricted: verbs `%s %d %v %q %f %t %%`, flags `-` and `0`, width and precision up to 3 digits |
| | `print`, `println`, `html`, `js`, `urlquery` | the standard ones, with output capped at 256 KiB |
| Time | `date "layout" t` | format in the endpoint's zone (`render.timezone` by default) |
| | `dateIn "Europe/Berlin" "layout" t` | format in the named zone |
| | `unix t`, `since t`, `duration seconds` | unix seconds; elapsed time since `t` as `5m 12s`; seconds as `42s`, `5m 12s`, `3h 4m`, `2d 5h` |
| Emoji | `statusEmoji status`, `severityEmoji severity` | 🔥 / ✅ / ❔; 🔴 🟠 🟡 🔵 ⚪ (empty when `render.emoji=false`) |
| Markup | `bold s`, `italic s`, `code s`, `pre s` | formatted for the dialect (HTML tags, MarkdownV2, WhatsApp markers, or plain text) |
| | `link url text` | a hyperlink; plain escaped text unless `url` is a safe `http(s)` URL |
| | `raw s` | passes text through **unescaped**; avoid it on alert data |

`t` for the time functions is an RFC 3339 string (`.StartsAt`) or unix seconds (`.StartsAtUnix`); `layout` is Go's reference-time layout (`"2006-01-02 15:04 MST"`, at most 64 bytes). An unknown or empty time yields an empty string.

### 9.4 Dialects and length

| Dialect | When | Escaping |
| --- | --- | --- |
| `telegram_html` | Telegram `parse_mode: HTML` (default) | `&`, `<`, `>`, `"` |
| `telegram_markdownv2` | `parse_mode: MarkdownV2` | the MarkdownV2 special characters |
| `plain` | Telegram `parse_mode: none` | none |
| `whatsapp` | WhatsApp | a zero-width space breaks accidental `*`, `_`, `~`, `` ` `` formatting |

Length is measured as **visible UTF-16 units** (HTML tags and escapes do not count). When a message is too long the relay first drops the least important alerts (lowest severity, resolved after firing) and appends "… and N more alerts"; if it is still too long it renders the **compact** variant (the default templates then omit descriptions and links); as a last resort it truncates safely (never inside a tag). The budget is `min(provider limit, max_message_length)`: Telegram 4000, WhatsApp 4096.

### 9.5 Examples

Short and sweet:

```gotemplate
{{ statusEmoji .Status }} {{ bold .Title }}
{{ range .Alerts -}}
{{ severityEmoji (label .Labels "severity") }} {{ .Name }}: {{ .Annotations.summary }}
{{ end -}}
```

Only what is firing, with a link and the instance:

```gotemplate
{{ range .Firing }}{{ bold .Name }} on {{ labelOr .Labels "instance" "unknown" }}
{{ optional "Details: " "" .Annotations.description }}
{{ link .GeneratorURL "Open" }}
{{ end }}
```

Durations and an overflow footer (works for WhatsApp too):

```gotemplate
{{ .Counts.Firing }} firing, {{ .Counts.Resolved }} resolved ({{ .Endpoint.Name }})
{{ range .Alerts }}- {{ .Name }} ({{ .Status }}) {{ if .Ended }}lasted {{ duration .DurationSeconds }}{{ else }}for {{ duration .DurationSeconds }}{{ end }}
{{ end }}{{ if .More }}and {{ .More }} more {{ plural .More "alert" "alerts" }}{{ end }}
```

Common labels and local time:

```gotemplate
{{ range sorted .CommonLabels }}{{ .Key }}={{ .Value }} {{ end }}
{{ range .Alerts }}{{ dateIn "Europe/Berlin" "2006-01-02 15:04 MST" .StartsAtUnix }} ({{ since .StartsAt }} ago)
{{ end }}
```

All four were run through the preview endpoint while writing this guide.

### 9.6 Preview

In the endpoint page's **Message text** the preview updates as you type. The same is available as an API: `POST /api/v1/preview` with a template and one of `sample` (for example `alertmanager/grouped`), a raw `payload`, or `request_id` (an alert you actually received while its payload is retained). It reports the detected source, the rendered text, its visible length against the limit, warnings, and with `"use_rules": true` and an `endpoint_id` one message per routing result. A preview never sends anything and never touches the delivery log or the dedupe state. At most 30 previews per minute per session. Example alerts shipped with the service: `alertmanager/v4_firing`, `v4_resolved`, `v4_zero_endsat`, `grouped`, `truncated`, and `grafana/firing`, `resolved`, `grouped`, `multi_alert`, `truncated`, `full`, `minimal`, `legacy` (`GET /api/v1/samples`).

### 9.7 Template checks and warnings

Before a template is saved (and while you type in the endpoint page) it is checked in two ways. **Errors** block saving; **warnings** never do.

**Errors.** The template must parse; it may not use forbidden constructs (`define`, `template`, `block`, `call`); and a dry run against built-in sample alerts must succeed. A typo in a built-in field, such as `.Titel`, fails the dry run and the message says what you probably meant: `Did you mean .Title?` (closest real field name). The check also reports the line.

**Warnings.** The relay reads the template and collects every label, annotation and tag it looks up: `.CommonLabels.severity`, `index .Labels "severity"`, `label .Labels "severity"`, `.Annotations.summary`, `.Tags.env` and the same inside `range .Alerts`, `with` and variables (`$l := .CommonLabels`). A name the endpoint has never carried is a warning, never an error, because alerts may legitimately leave a key out (a missing key renders as nothing):

| Code | Meaning |
|---|---|
| `unknown_label` | the label name was not seen on this endpoint |
| `unknown_annotation` | the annotation name was not seen |
| `unknown_tag` | the tag is not set on the endpoint and was not sent recently |
| `keys_unchecked` | a neutral note: no alerts were received yet, so label names cannot be checked |

Each warning has `line` and `column` where known, the `key`, and a `suggest` with the closest known name ("Did you mean "severity"?"). The editor offers a one-click fix. Plus the older lint warnings: `no_more_ref`, `unused_compact`, `nesting_deep`, `raw_on_data`.

**How the known names are learned.** Per endpoint, cached for 30 seconds: (1) the standard keys of the endpoint's source and the keys in the shipped sample alerts of that source; (2) the label and annotation keys of the last 50 received requests that kept their payload (`ingest.store_payloads`), read with the real source parser; (3) the keys that the endpoint's routing rules test; (4) the endpoint's default tags and the tags seen on those requests. When no payload has been read yet the endpoint counts as having no history and label and annotation names are not checked (`keys_unchecked`). A change to rules or tags shows up within 30 seconds, or at once in the save response.

**Where the warnings show up.** `POST /api/v1/templates/validate` (optional `endpoint_id` and `source` in the body), `POST /api/v1/preview` (the `warnings` of each message), and the `warnings` array of the endpoint and rule save responses (`line`, `column`, `key` and `suggest` are added only to template warnings; the existing `code` and `message` stay). Built-in default templates are not key-checked.

**Limits.** This is static analysis. It follows `.`, `$`, `with`, `range` over `.Alerts`, `.Firing` and `.Resolved`, `index .Alerts N`, and variables assigned with `:=` or `range`. It does not follow values passed through your own helper pipelines or computed keys (`index .Labels (print "a" "b")`), and only checks keys written as literals. A label that exists only in some alerts can be reported if it is not in the last 50 payloads. Dry-run errors are only found for code paths the sample alerts reach.

**Starter templates.** The editor's *Start from* picker offers **Minimal** (title and counts), **Standard** (the built-in default) and **Detailed** (all labels, notes, tags and links) for the provider and source of the endpoint (`starter_templates` in `GET /api/v1/meta`, per provider and source). They are written for the default message style and check without warnings.

---

## 10. WhatsApp setup

> ## WARNING: unofficial client, ban risk
>
> **Alert Relay talks to WhatsApp through [whatsmeow](https://github.com/tulir/whatsmeow), an UNOFFICIAL, reverse-engineered client of the WhatsApp multi-device protocol.** WhatsApp does not offer an official way to send messages like this.
>
> - Using it **can violate WhatsApp's Terms of Service**.
> - **The linked phone number can be banned**, temporarily or permanently, without warning.
> - **Use a dedicated number**, never your personal or business-critical one.
> - **Keep volumes low.** Prefer one group or a few known recipients. Never message people who did not expect it.
> - The default send limits (`ratelimits.whatsapp.*`: 4 s between messages plus jitter, 10 per minute, 500 per day) are **unverified, conservative guesses**; there are no official numbers.
> - WhatsApp can change its protocol at any time and break this client until Alert Relay is updated (the page then says "update Alert Relay").
>
> Telegram uses an official Bot API and has none of these risks.

### 10.1 Enable it

WhatsApp is **off by default** (the development config `deploy/config.dev.yaml` turns it on). Turn it on and restart:

```bash
export ALERT_RELAY_WHATSAPP__ENABLED=true
# optional: show the QR code in the terminal at startup when no phone is linked and stdout is a terminal
export ALERT_RELAY_WHATSAPP__PAIRING__TERMINAL=true
```

While `whatsapp.enabled=false` the provider is not started and endpoints for WhatsApp are rejected when saved. The WhatsApp session lives in the application database (the same SQLite file or Postgres database), so it survives restarts and needs no extra volume beyond the database's.

### 10.2 Pair a phone: web admin

1. Open **WhatsApp** in the admin and press **Pair phone**.
2. A QR code appears and refreshes by itself (about every 20 seconds, for up to `whatsapp.pairing.timeout`, default 3 minutes).
3. On the phone: WhatsApp > **Settings > Linked devices > Link a device**, and scan the code.
4. The page switches to *Connected* and shows the linked phone number.

The QR code is a secret: it exists only in memory, is shown only to a signed-in admin over a no-store stream, and is never logged or stored.

### 10.3 Pair a phone: terminal (optional)

With `whatsapp.pairing.terminal=true`, no linked phone, and stdout attached to a terminal, `alert-relay serve` prints `Scan with WhatsApp: Settings > Linked devices (code refreshes automatically)` and a QR code made of text blocks; it refreshes with each new code and prints `WhatsApp linked.` on success. Without a terminal (Docker without `-t`, systemd, a log pipe) it logs `whatsapp is not paired; terminal pairing needs a TTY, use the admin page /whatsapp` and you use the web page. Both ways can run at the same time.

### 10.4 Create the endpoint

Create an endpoint with destination **WhatsApp**: **Phone number or group** is a phone number with the country code (`+4915112345678`; spaces, dashes and parentheses are tolerated) or a group JID ending in `@g.us`. Only plain text messages are supported. Rules can override the destination per rule (the per-rule "Send to a different number or group").

### 10.5 Logout and re-pair

- **Log out** unlinks the device (and removes the stored session). **Re-pair with another phone** does a logout and starts pairing again. If you unlink the device from the phone instead, Alert Relay notices, shows a red *Needs pairing* state, stops sending, and exports the state in `alertrelay_whatsapp_connection_state`.
- Messages for an unlinked or disconnected WhatsApp wait in the queue (they do not use up retries) and are sent after you reconnect, as long as they are younger than `queue.max_age` (6 hours).
- **Reconnect** is needed after *stream replaced* (WhatsApp is open in another place that took over the connection) or *client outdated*. A temporary ban pauses sending and resumes by itself.

### 10.6 Session persistence and single instance

The linked-device keys are stored by whatsmeow in `whatsmeow_*` tables of the application database. **They are not encrypted by Alert Relay**; protect the database file or server and the disk (see [section 14](#14-security-model)). After a restart the phone reconnects without a new QR code.

**Run exactly one instance per WhatsApp session**, even with Postgres: a second connection makes WhatsApp disconnect both. With Postgres and `whatsapp.single_instance_lock=true` (default) a second instance stays "owned by another instance" and defers its WhatsApp messages; instances that must not run WhatsApp set `whatsapp.enabled=false`.

---

## 10a. Choosing a destination

Instead of typing a phone number or a chat id, the admin can offer a **picker** for the destination: a searchable list of the people, groups and channels the connected account can reach. It is backed by `GET /api/v1/destinations` (see [section 16](#16-api-reference-summary)); typing the value by hand stays possible and is always the fallback.

**WhatsApp** lists the groups the linked phone has joined (one query to WhatsApp) and the contacts WhatsApp has shared with this device (read from the local session store, no network). Only real people on the normal WhatsApp server are listed: not your own number, not the status broadcast, not entries without a phone number, not bots. A person's name is the saved name, else the profile name, else the business name, else the phone number. **The picker cannot show your conversations.** WhatsApp has no "list my chats" call for linked devices; recent chats only arrive through a history sync, which Alert Relay does not store. So a person you chat with but who is not in the contact list may be missing: type their number. Because WhatsApp is ban-sensitive the answer is cached for 60 seconds, **Refresh** is honoured at most once every 15 seconds (in between you get the cached list, `cached: true`), and nothing is asked while the phone is not connected (`409 not_connected`: pair on the WhatsApp page first).

**Telegram** needs a bot connection (`connection_id`). A bot cannot list its chats, so the list is built from what the bot knows: the chats that **wrote to the bot**, the groups it was **added to**, and the channels it **administers** (read with `getUpdates` *without* an offset, so no update is ever confirmed or taken away from anything else reading the bot; Telegram keeps updates for about 24 hours), plus the chat ids your endpoints on this connection already use (their names are looked up with `getChat`, at most 20 calls, remembered for 10 minutes). A chat the bot left or was removed from is dropped. If the list is empty or short, send any message to the bot or add it to your group and press **Refresh** (honoured at most once every 5 seconds; the list is cached for 60 seconds per connection). If the bot has a **webhook** set, Telegram refuses `getUpdates`: the list then only has the chats your endpoints already use, with a note.

Names come from other people (a group title can be anything), so they are shown as plain text and never as markup; control characters are removed and they are cut at 100 characters. Responses never contain the bot token. The list is limited to 500 entries (use the search box), groups and channels first, then by name.

---

## 11. Routing rules and muting

Without rules every alert goes to the endpoint's destination with the endpoint's template (the implicit **default** rule). Rules let you split, redirect and silence alerts.

### 11.1 How rules are applied

Rules are ordered per endpoint (at most 100). **Each alert is matched on its own**, against the enabled rules in order:

1. The first rule that matches **claims** the alert, unless that rule has **continue** set, in which case the alert is also offered to the later rules.
2. An alert that no rule claimed goes to the default rule (the endpoint destination and template).
3. Alerts claimed by the same rule form one message; so a group can be **split** into several messages (one per rule, ordered by rule position, default last). A rule with **continue** can send the same alert to several destinations.
4. For each message (a *sub-group*) the status, common labels and common annotations are **recomputed** over its alerts, and Grafana's own title and message are dropped in favour of a computed title. When a rule claims the whole group the sender's values are kept.
5. The rule's **action** is `deliver` (use the rule's template and destination override if set, else the endpoint's) or `mute` (the alerts are logged as *Muted*, never sent, never marked for repeat suppression).

A rule is skipped when it is disabled, when it is a mute rule whose `mute_until` has passed, or (defensively) when a stored rule no longer validates.

To deliver *only* some alerts, finish the list with a catch-all mute rule (an empty match, which matches everything).

### 11.2 Match grammar

A rule's match has optional `sources` (`grafana`, `alertmanager`), an optional `status` (`firing` or `resolved`, tested on each alert), and up to 20 `conditions`, **all of which must hold (AND)**. A condition is a `field`, an `op`, and a `value` (or `values` for `in` and `not_in`):

| Field | Reads |
| --- | --- |
| `label.<name>` | the alert's label (a missing label is the empty string) |
| `annotation.<name>` | the alert's annotation |
| `status` | the alert's status (`firing` or `resolved`) |
| `tag.<name>` | a [tag](#11a-tags) of the request (same for every alert of it; a missing tag is the empty string). The name is a tag name: `[a-z][a-z0-9_]{0,31}` |
| `group_label.<name>` | a label of the group (same for all alerts of the request) |
| `common_label.<name>` | a common label of the group |
| `receiver` | the sender's receiver / contact point name |

Label names match `[A-Za-z_][A-Za-z0-9_.-]*`; tag names are stricter (`[a-z][a-z0-9_]{0,31}`, lower case). `tag.<name>` takes the same operators as `label.<name>`.

| Operator | True when |
| --- | --- |
| `eq`, `ne` | equals, differs (`ne` is true for a missing label) |
| `in`, `not_in` | equals one of 1 to 50 non-empty `values` (`not_in` is true for a missing label) |
| `re`, `not_re` | matches / does not match a [RE2](https://github.com/google/re2/wiki/Syntax) pattern, **fully anchored** (`warn.*` means the whole value; use `.*warn.*` for "contains"), at most 256 bytes; flags like `(?i)` work |
| `contains` | the value contains the text |
| `exists`, `not_exists` | the value is non-empty / empty or missing |

Rule names are 1 to 100 characters. The UI offers label, annotation and receiver conditions in plain words ("is", "is not", "contains", "matches the pattern", "is one of", "is set"); group and common labels, `tag.<name>` and `status` conditions are available through the API.

### 11.3 Actions

- **Per-rule template.** A rule's template replaces the endpoint's for the alerts it claims.
- **Destination override.** A JSON object merged over the endpoint's destination with **JSON Merge Patch (RFC 7386)** semantics: a key replaces the value, nested objects merge, **`null` deletes a key**, and `{}` changes nothing. Example: with endpoint destination `{"chat_id":"-100111","parse_mode":"HTML"}`, the override `{"chat_id":"-100222","thread_id":7}` gives `{"chat_id":"-100222","parse_mode":"HTML","thread_id":7}`, and `{"parse_mode":null}` gives `{"chat_id":"-100111"}`. The merged result is validated by the provider; if it is not valid the relay logs a warning and uses the endpoint's destination.
- **Mute.** `action: mute` takes no template, no override, and cannot use `continue`. `mute_until` (an RFC 3339 time) ends the mute automatically; without it the mute lasts until you change the rule. The UI's **Mute all alerts** creates a rule named "Muted from the web page" with an empty match.

Example API rule: send warnings to another chat and topic.

```json
{
  "name": "warnings to other chat",
  "enabled": true,
  "match": { "conditions": [ { "field": "label.severity", "op": "eq", "value": "warning" } ] },
  "action": "deliver",
  "destination_override": { "chat_id": "-100555", "thread_id": 7 }
}
```

A rule with a bad regex is rejected with `422` and the field path (`match.conditions[0].value: invalid regex: ...`).

---

## 11a. Tags

**What.** A *tag* is a small `name=value` pair that travels with **one webhook request**. Use tags to say things the sender does not say itself: which environment (`env=prod`), which team (`team=db`), which cluster. Tags are available in message templates (`{{ .Tags.env }}`) and in routing rules (`tag.env`), they are stored with the request in the delivery log, and they are part of the deduplication identity.

**Why.** One Grafana or Alertmanager can feed several endpoints, and several senders can feed one endpoint. Tags let the same endpoint tell them apart (a different chat for `env=staging`, a "[PROD]" prefix in the message) without editing every alert rule.

**The three ways to set a tag.** In increasing precedence (a later one overrides an earlier one with the same name):

1. **Endpoint default tags**: set on the endpoint (`tags` in the API, at most 20). They apply to every request of that endpoint.
2. **URL args** of the webhook URL: `POST /webhook/telegram/<endpoint id>?env=prod&team=db`. A repeated arg uses its last value.
3. **Headers** `X-Alert-Relay-Tag-<Name>: <value>`, for senders that can add custom headers: `X-Alert-Relay-Tag-Env: prod`. The name is case-insensitive.

```bash
curl -X POST "$B/webhook/telegram/<endpoint id>?env=prod&team=db" \
  -H 'Authorization: Bearer <secret>' -H 'X-Alert-Relay-Tag-Region: eu' \
  -H 'Content-Type: application/json' --data-binary @testdata/alertmanager/v4_firing.json
# the message sees {{ .Tags.env }}=prod, {{ .Tags.team }}=db, {{ .Tags.region }}=eu
```

Use tags in a template: `[{{ .Tags.env }}] {{ .Title }}` (a missing tag renders as nothing, like a missing label; wrap with `{{ if .Tags.env }}...{{ end }}` for an optional prefix). Use them in a rule: `{"field": "tag.env", "op": "eq", "value": "prod"}` (same operators as `label.<name>`). The setup guide of each endpoint (`GET /api/v1/endpoints/{id}/setup`, and the endpoint page) has a "Tags (optional)" block with the URL and header examples.

**Limits and rules.**

| Rule | Value |
| --- | --- |
| Name | lower case `[a-z][a-z0-9_]{0,31}` (upper case is folded to lower case; `-`, `.` and spaces are not allowed) |
| Value | 1 to 128 printable characters; control characters (newlines, tabs, NUL) are stripped, and surrounding space is trimmed |
| Count | at most 20 tags per request (and 20 default tags per endpoint); extra tags are dropped (names are taken in alphabetical order within each source, defaults first) |
| Reserved names | `secret`, `token`, `key`, `password`, `passwd`, `auth`, `authorization`, `api_key`, `apikey`, `signature` are always dropped |

**A bad tag never refuses an alert.** An invalid, reserved or surplus tag is **dropped**: the request is processed with the remaining tags, a `debug` log line names the tag and the reason (never the value), and `alertrelay_tags_dropped_total{reason}` counts it (`invalid_name`, `invalid_value`, `reserved`, `limit`). In the admin API (endpoint default tags, test sends) the same problems are rejected with `422` and the field path `tags.<name>`, so you see the mistake instead of losing a tag silently.

**Deduplication.** The sorted tag set is part of the retry-idempotency key and of the repeat-suppression state **only when the request has tags**. So `env=prod` and `env=staging` of the same alert are two deliveries and two repeat states, while a request without tags gets exactly the key it always had (upgrading changes nothing for untagged traffic).

**Where tags show up.** In the rendered message and rules (above); in `GET /api/v1/requests` and `GET /api/v1/requests/{id}` (`"tags": {"env": "prod", "region": "eu"}`, always an object); in `GET /api/v1/deliveries/{id}` (`tags` of the request that produced it); and as `tags` on the endpoint resource (the defaults) in create, patch, get and list. `PATCH /api/v1/endpoints/{id}` with `tags` **replaces the whole default set**; `{}` clears it; leaving `tags` out keeps it.

```json
{ "name": "prod", "tags": { "env": "prod", "region": "eu" } }
```

**Security note.** Tags are **not secrets and not trusted**. Do not put a token, password or key in a tag: tags are stored in the request log, appear in the messages sent to your chat, and (as URL args) can show up in the logs of any proxy in front of the relay. The relay never logs the query string and never reads credentials from it; the endpoint secret still travels only in a header (or the HMAC signature header) and the body. Tag values are escaped for the message style (HTML, MarkdownV2, WhatsApp) exactly like label values, so a tag cannot inject markup.

---

## 12. Deduplication and repeat suppression

Two independent mechanisms. Both are [tag](#11a-tags)-aware: when a request carries tags, the sorted tag set is part of the key and of the state (untagged traffic keeps exactly the keys it always had).

**Retry idempotency (always on).** A sender that retries after an error sends the identical request. Each message gets a key computed from the endpoint, the alerts' fingerprints, statuses, start and end times, the group key, and the routing result. A message whose key already exists is skipped; if nothing new was inserted the answer is `200 {"status":"duplicate"}` (a 2xx, so the sender stops retrying). The window is `dedupe.idempotency_window` (default 2 minutes). Keep it **below** your senders' smallest `group_interval` / `repeat_interval`. Admin test messages are never deduplicated.

**Repeat suppression (per endpoint, off by default).** Alertmanager and Grafana re-send the whole group every `repeat_interval` (hours). If you want to be told once, set **Repeated alerts** on the endpoint (UI choices: 5 minutes, 15 minutes, 1 hour, 1 day; API `repeat_suppress_seconds`: 0 or 60 to 2592000; the config key `dedupe.default_repeat_window` (4h) is validated but is not read by the UI or API in this build). An alert *state* (endpoint, source, fingerprint, status, start time) that was already delivered is skipped while its mark lives (the mark expires the window after the last delivery):

- A **resolved** notification is a new state and is delivered.
- An alert that **fires again** after resolving has a new start time and is delivered.
- A repeat that also contains one new alert delivers a message about the **new alert only**.
- When everything in a message was already notified, one *Skipped* (`suppressed`) delivery row explains it and the answer is `200 {"status":"suppressed"}`.
- Muted alerts are never marked. Marks are written only when the delivery row is really inserted, so a retried request cannot extend a mark. Test messages bypass suppression.

---

## 13. Queue, retries, dead letters and backpressure

Accepted messages are stored in the database (an outbox) in the **same transaction** as the request log, so an accepted `202` is durable: a crash or restart loses nothing. `queue.workers` workers (default 4) claim due rows and send them.

| Outcome of a send | What happens |
| --- | --- |
| Delivered | Row becomes `delivered`; the provider's message id is stored. |
| Temporary failure (network, 5xx, timeouts) | Counted retry with exponential backoff. |
| Rate limited (Telegram `429`), or the per-destination limit is busy, or WhatsApp is not connected | **Deferred** without using up a retry. |
| Permanent failure (revoked token, chat not found, invalid destination, deleted connection) | Row becomes `dead` at once. |
| Retries used up (`queue.max_attempts`, 12) or older than `queue.max_age` (6 h) | Row becomes `dead` (`exhausted` or `expired`). |
| Shutdown while sending | Released back to `pending`, not counted. |

**Backoff** (`queue.backoff.*`): about 10 s, 20 s, 40 s, 80 s, 160 s, 320 s, 640 s, then 15 minutes (±20 % jitter), roughly 81 minutes before the 12th failure dead-letters the row. **Dead letters** stay visible under *Failed*, with the sanitised error and every attempt; press **Retry** (or `POST /api/v1/deliveries/{id}/retry`) to requeue, or let `retention.deliveries` (14 days) purge them. They are counted in `alertrelay_queue_depth{status="dead"}` and `alertrelay_dead_letters_total`.

Delivery is **at least once**: a crash between a successful send and recording it can send the same message twice (rarely). Order is best effort: a retried "firing" can arrive after a later "resolved".

**Backpressure.** When `pending + leased` rows reach `queue.max_depth` (5000), or the database is unavailable, ingest answers **`503 {"error":"service unavailable"}` with `Retry-After`** (`queue.retry_after`, 30 s). Those, the body-size limit (`413`) and a slow or unavailable database are the only reasons a valid alert is refused: there is no per-endpoint rate limit. The Telegram and WhatsApp send pacing (`ratelimits.*`, see section 8 and 10) only delays sending from the queue; it never rejects an alert.

- **Alertmanager retries on 503** (and on any 5xx or network error) with its own backoff; the notification is not lost unless Alertmanager gives up within the flush.
- **Grafana** treats any non-2xx as a failed notification; how and when it retries was not verified for this guide.
- Everything other than 5xx is *not* retried by Alertmanager (see [6.3](#63-what-alertmanager-does-with-the-answer)); this is why overload is `503`, never `429`.

### 13.1 Queue backends

`queue.driver` selects how the workers learn which delivery is due. In both backends **the SQL database is the source of truth**: delivery rows, attempts, status, leases, deduplication, the request log and everything the web admin shows live there, and `queue.max_depth` backpressure counts database rows.

| | `local` (default) | `redis` |
| --- | --- | --- |
| How workers find work | Poll the database every `queue.poll_interval` | Take due ids from Redis, then claim them in the database |
| Extra infrastructure | None | Redis 6.2 or newer |
| Instances | One process per SQLite file; several on Postgres | Several on Postgres (SQLite works but gains nothing) |
| If it breaks | Not applicable | Falls back to database polling, loses nothing |

**When to use which.** Use `local` unless you run several replicas on one Postgres and want the claim traffic off the database, or you already operate a Redis. A single instance gains nothing from Redis. Both backends deliver at least once and fence every send with a database lease, so the choice never changes delivery semantics.

**How `redis` works.**

1. **Enqueue.** The request, the delivery rows and the repeat marks are committed in one database transaction exactly as with `local`. After the commit the ids of the new rows are added to Redis, scored by their due time. If that push fails, the delivery is still safe in the database.
2. **Take.** A worker takes due ids from Redis with one atomic script that also hides them from other instances for `queue.redis.lease_timeout` (default 3 m).
3. **Claim.** The id is then claimed in the database by id with the usual lease owner (`UPDATE ... RETURNING`, `FOR UPDATE SKIP LOCKED` on Postgres). If the row is already delivered, leased by someone else, or not yet due, the id is simply dropped from Redis. Two instances therefore never both send the same row; a lease that expires mid-send keeps the existing at-least-once behaviour.
4. **Reschedule.** Retries, backoff, "not connected" and rate-limit deferrals write the new `next_attempt_at` to the database and then the score to Redis. Delivered and dead rows are removed from Redis.
5. **Reconcile.** Every `queue.redis.reconcile_interval` (default 5 s) due rows that Redis does not know are announced again (due now or within one interval, and leased rows whose lease expired). A flushed or restarted Redis, a failed push and a crashed instance are all repaired within one interval.

**What Redis stores.** One sorted set, `<queue.redis.key_prefix>due` (default `alert-relay:due`): delivery ids scored by due time in unix milliseconds. No payload, message text, destination, token or secret ever goes to Redis; there are no other keys. **Redis may be flushed or lost at any time without losing a delivery** (`FLUSHALL`, a restart without persistence, an eviction): the database still holds every row and the reconciler repopulates the set. Run it without persistence. Instances that share a key prefix share one queue, and two separate deployments must use different prefixes (or databases).

**Failure modes.**

| Situation | Behaviour |
| --- | --- |
| Redis unreachable at start | The service starts normally and polls the database; the state is `down` until Redis answers. |
| Redis goes down | The next call fails, then every call answers at once (nothing waits on a dead network) and one probe per 2 s checks again. Workers poll the database like `local`. Ingest keeps accepting alerts. `/readyz` stays OK (it never depends on Redis). |
| Redis returns | The next successful call resumes Redis dispatch and logs it; the reconciler runs immediately. |
| Redis flushed or restarted empty | The reconciler announces the due rows again within `queue.redis.reconcile_interval`. |
| Redis slow | Bounded by `queue.redis.dial_timeout`, `read_timeout` and `write_timeout`, then treated as down. |
| Database unavailable | As with `local`: claims fail, ingest answers `503`, `/readyz` fails. |

You can see the state in the web admin (Settings, Server status, *Queue backend*), in `GET /api/v1/system/status` (`queue.backend`: `driver`, `up`, `detail`, `since`), in the gauge `alertrelay_queue_backend_up{backend="redis"}`, in the counter `alertrelay_queue_backend_errors_total{op}`, and as a `warn` log line at most every 30 s (`queue backend unreachable; polling the database instead`).

**Securing the Redis connection.** Treat the Redis as sensitive infrastructure even though it holds only ids: anyone who can write to it can delay or reorder deliveries (not alter or forge them, because every id is checked against the database).

- Set a password: `queue.redis.password` (secret: environment `ALERT_RELAY_QUEUE__REDIS__PASSWORD` or the config file, never a flag, redacted in logs, dumps and error messages, never in `deploy/config.example.yaml`). For Redis 6 ACLs add `queue.redis.username` and give that user only `~<key_prefix>* +@connection +zadd +zrem +zrangebyscore +eval +evalsha` (the Lua script runs through `EVALSHA`/`EVAL`; `+@connection` covers `AUTH`, `HELLO` and `PING`). This exact rule set is exercised by the tests against Redis 7.
- Use TLS whenever Redis is not on the same host or private network: `queue.redis.tls.enabled=true`, `queue.redis.tls.ca_file` for a private CA, `queue.redis.tls.server_name` when you connect by IP or an alias. TLS 1.2 or newer is enforced and certificates are always verified (there is no skip-verify option).
- Do not publish the port to the internet. A non-loopback address without TLS or without a password logs a warning at start (`alert-relay config check` shows it too).

```yaml
queue:
  driver: redis
  redis:
    addr: redis.internal:6379
    tls: { enabled: true, ca_file: /etc/alert-relay/redis-ca.pem }
    # password: ALERT_RELAY_QUEUE__REDIS__PASSWORD in the environment
```

**Multi-instance notes.**

- Run several instances on **Postgres** plus one Redis. With SQLite the database file belongs to one process, so Redis adds nothing (a warning says so).
- Ingest may hit any instance; the pipeline commits to the shared database and announces the rows to the shared Redis, so any instance's workers may send them.
- Rate limits (`ratelimits.*`) are **per process**: two instances on one Telegram chat can together send faster than one would. Telegram's `429` is still honoured and deferred.
- WhatsApp keeps one linked-device session: set `whatsapp.single_instance_lock` (the default) so only one instance connects, and expect messages for WhatsApp endpoints to wait there while other instances send the rest.
- The in-memory endpoint cache (`ingest.endpoint_cache_ttl`) is per instance; edits made on one instance reach the others after the TTL.
- Backpressure (`queue.max_depth`) uses the database count, so all instances shed load together.
- Needs Redis 6.2 or newer (`ZADD ... LT`).

Compose: `make compose-up-redis` starts `alert-relay-redis` (Postgres + a password-protected `redis:7-alpine` without persistence, not published to the host).

---

## 14. Security model

### 14.1 Ingest authentication

Every endpoint has an authentication mode; there is no "none". The URL contains a random 128-bit endpoint id (a locator) and the **secret** is the credential; both are needed.

| Mode | The sender provides | Notes |
| --- | --- | --- |
| `bearer` (default) | `Authorization: Bearer <secret>` | The scheme name is case-insensitive. |
| `basic` | `Authorization: Basic base64(<username>:<secret>)` | The username is stored per endpoint. |
| `header` | `<header name>: <secret>` | Header name chosen per endpoint; not `Authorization`, `Host`, `Content-*`, `Cookie`, `Proxy-*`. |
| `hmac` | `<signature header>: <hex>` (+ optional timestamp header) | Grafana only, API only; see [5.4](#54-hmac-grafana-only). |

Secrets are generated by the server (32 random bytes, base64url, 43 characters) and **shown once**. They are compared in constant time against every currently valid secret. Errors are generic: `401 {"error":"unauthorized"}` for any credential problem, `404 {"error":"not found"}` for an unknown id, disabled endpoint or service mismatch. Failures are throttled per endpoint and client address (`ingest.auth_failure_limit_per_min`, 30 per minute): once the budget is spent, a request that fails authentication is answered `429` instead of `401`, while a request with valid credentials is still processed. See [section 14.6](#146-rate-limiting). The client address is the TCP peer, or the right-most untrusted `X-Forwarded-For` entry when the peer is listed in `server.trusted_proxies`.

**Secret rotation.** *Create a new secret* in the UI (or `POST /api/v1/endpoints/{id}/secret/rotate` with `{"grace_seconds": 86400}`, 0 to 604800) makes a new primary secret and keeps the previous one valid for the grace period, so both authenticate while you update the sender. `finish-rotation` drops the old one immediately.

Other ingest limits: bodies up to `ingest.max_body_bytes` (1 MiB, else `413`); `Content-Type: application/json` required (`415`; `ingest.require_content_type`); only `POST` and `PUT` (`405`).

### 14.2 Admin authentication

- Credentials come from configuration only: `admin.username` and `admin.password_hash` (argon2id PHC string, or bcrypt `$2a$`/`$2b$` with cost 10 or more). Create the hash with `alert-relay hash-password`.
- Login: `POST /api/v1/auth/login`. Failures are identical for every cause. Login is rate limited: `admin.login_attempts_per_min` attempts per client address (an IPv6 client counts as its /64), a hard block of the same size per username and address after failures, and soft username-wide and global failure budgets that only hold back addresses that have not logged in successfully before. See [section 14.6](#146-rate-limiting).
- Sessions: a random token in a cookie named `__Host-ar_session` (when `admin.cookie_secure=true`, the default) or `ar_session` (when false, with a startup warning), `HttpOnly`, `SameSite=Strict`, `Path=/`; the database stores only a hash of the token. Absolute lifetime `admin.session_ttl`, idle timeout `admin.idle_timeout`.
- **CSRF protection** for every non-`GET` request: the `X-CSRF-Token` header (from `/api/v1/auth/session` or the login response) **and** a same-origin `Origin` header matching the admin address (`server.public_url` while the admin shares the main listener, `admin.public_url` or the derived address when it has its own listener), the request `Host` when no address is configured, or `admin.allowed_origins`. Behind a proxy set the address correctly (or add the browser-facing origin to `admin.allowed_origins`), otherwise actions fail with `403 forbidden_csrf`. With a separate admin listener the public address is **not** an accepted origin for admin actions.
- Responses carry `Content-Security-Policy` (scripts and styles only from the service itself, no inline code), `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`, and `Strict-Transport-Security` when `server.hsts=true`. No CORS headers are ever sent.

### 14.3 Encryption at rest and key rotation

Endpoint secrets and Telegram bot tokens are encrypted with **AES-256-GCM** (random nonce per value; additional authenticated data binds each value to its table, column and row). Keys are in `crypto.keys` (id to base64 of 32 bytes), the active one in `crypto.active_key_id`; keys never live in the database. The admin password is stored only as a hash in your configuration. WhatsApp device keys are stored by whatsmeow in plain database columns: protect the database and its backups.

At startup the service refuses to run if stored data uses a key id that is not configured (`secret key "k1" is referenced by stored data but not configured`).

**Key rotation procedure** (commands run against the same configuration the service uses):

1. `alert-relay gen-key` and choose a new id, for example `k2`.
2. Add it **next to** the old key and make it active: `ALERT_RELAY_CRYPTO__KEYS__K1=<old>`, `ALERT_RELAY_CRYPTO__KEYS__K2=<new>`, `ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID=k2`. Restart. New secrets are sealed with `k2`; `k1` still opens the old ones.
3. `alert-relay secrets status` prints how many encrypted values use each key id:

   ```text
   key k1: 3 values
   key k2: 0 values (active)
   ```

4. `alert-relay secrets rotate --dry-run` reports how many values would move (`dry run: 3 values would move to key k2`); `alert-relay secrets rotate` re-encrypts them in batches of 100 (`re-encrypted 3 values with key k2`). It is idempotent and safe to interrupt. **With SQLite stop the service first** (single-process database file).
5. When `secrets status` shows `key k1: 0 values (unused, can be removed)`, remove `k1` from the configuration and restart; startup proves nothing still needs it.

If a key was **compromised**, do the steps above and also rotate every endpoint secret and replace every Telegram bot token (BotFather `/revoke`): someone with the database and the old key could have read them. If a key is **lost**, the stored secrets cannot be recovered: re-enter the bot tokens and rotate the endpoint secrets. Keep key backups separate from database backups.

### 14.4 What is logged and what never is

Secrets, tokens, `Authorization` headers, cookies, session tokens, signatures, DSNs and WhatsApp QR codes are never logged. A redaction layer wraps every log handler: attribute names that look like secrets (`password`, `secret`, `token`, `authorization`, `cookie`, `dsn`, `qr`, `signature`, ...) are replaced by `[REDACTED]`; values and messages are scrubbed for Telegram bot tokens, `Bearer`/`Basic` credentials, credentials in URLs, QR payloads and cookie lines; and every configured secret and every decrypted endpoint or connection secret is registered for exact-match scrubbing. Errors stored in the delivery log are sanitised the same way. The HTTP access log records method, route pattern (the webhook path is logged as `endpoint_id`, not as a URL), status, duration, size, request id, client address, `User-Agent` and `Content-Type`; query strings are not logged. `alert-relay config check` prints secrets as `[REDACTED]`. A canary test drives the whole system with sentinel secrets and asserts none appears in a log line, API response or delivery row, in both log formats.

### 14.5 Other protections

- **SSRF:** no outbound URL is user-controlled. The only outbound HTTP is the Telegram Bot API at the fixed `telegram.api_base_url` (no redirects followed); links in alerts are only emitted as text, never fetched.
- **Request limits:** body size, `server.read_header_timeout`, `read_timeout`, `idle_timeout`, the failure, invalid-payload and unknown-endpoint budgets of [section 14.6](#146-rate-limiting), template cost limits, preview rate limit. Valid alerts are not rate limited.
- **Tags:** [webhook tags](#11a-tags) are untrusted input: escaped like label values in every message style, validated (name grammar, 128-character values, control characters stripped, at most 20, credential-like names refused), never a reason to refuse an alert, and never a credential source. The query string is not logged; the access log records the route and endpoint id only.
- **Process:** the image runs as a non-root user on a distroless base; the SQLite file and log files are created `0600`; all SQL is parameterised.
- **TLS:** terminate TLS at a reverse proxy (recommended), or set `server.tls.cert_file` and `key_file`; set `server.hsts=true` once HTTPS works.
- **Not covered:** a leaked endpoint secret allows forged alerts until rotated; a stolen database together with the key exposes stored secrets; a compromised admin browser can act as the admin.

### 14.6 Rate limiting

The policy in one sentence: **login is rate limited, requests that are unauthenticated or invalid are rate limited, and a valid authenticated alert is never rate limited.**

- **Valid alerts.** There is no per-endpoint or global rate limit on an alert that authenticates and parses. The only things that can refuse it are real capacity: queue backpressure (`503` with `Retry-After` when `pending + leased` reaches `queue.max_depth`), the body size limit (`413`) and an unavailable database. The per-endpoint field `rate_limit_per_min` was removed from the API and the UI; the database column is kept but reserved and never read, and old clients may still send the field (it is ignored). The Telegram and WhatsApp send pacing (`ratelimits.*`) only spaces out sending from the queue; it delays messages, it never rejects an alert.
- **Failed authentication and other unauthenticated rejections.** Budget `ingest.auth_failure_limit_per_min` (30 per minute, burst 30) per endpoint and client address (an IPv6 client counts as its /64). Wrong credentials, a wrong method, and, for HMAC endpoints (which are authenticated after the body is read), a wrong content type, an oversized or unreadable body all spend it. When it is spent, a request that fails is answered `429 {"error":"too many requests"}` with `Retry-After` instead of `401`, is not counted again, and reveals nothing about the credential. A request that presents valid credentials is still verified and processed normally, so a noisy neighbour behind the same proxy address cannot lock Alertmanager or Grafana out.
- **Authenticated but invalid payloads** (`400`, `413`, `415`, `422`). A separate budget, `ingest.invalid_payload_limit_per_min` (60 per minute; 0 means unlimited), per endpoint and client address. It is consulted only after a request was found invalid, so it never affects a valid one; once spent, further invalid outcomes answer `429` with `Retry-After`.
- **Unknown endpoint ids.** Ids that are not exactly 32 lower-case hex characters are answered `404` at once, without a lookup. Well-formed ids that turn out unknown, disabled or for another service spend `ingest.unknown_endpoint_limit_per_min` (60 per minute) per client address; when it is spent, a request for an id that was not a live endpoint recently is answered `429` without a database read. Real endpoints stay reachable for a client over that budget: a cached entry is served even when stale (refreshed at most every 5 seconds), and an endpoint created or edited through the admin API is reachable at once.
- **Login.** `POST /api/v1/auth/login` is limited as described in section 14.2 (`admin.login_attempts_per_min`): per client address for every attempt, a hard block per username and address after failures, and soft username-wide and global failure budgets that hold back only addresses that never logged in successfully. Correct credentials from an address that logged in before are never refused. Trade-off: during a sustained distributed attack on the admin name, a first login from a brand-new address waits until the budgets refill.
- **What the sender sees and does.** `401` for a bad credential (until the budget is spent, then `429`), `429` with `Retry-After` for the budgets above, `503` with `Retry-After` for real capacity. Alertmanager drops a notification on any `4xx` (including `429`) and retries only `5xx`; Grafana retries failed notifications at its next evaluation. Neither happens to a valid alert.
- **Stored secrets.** The admin password is stored as an argon2id hash, never encrypted or reversible; session ids are stored hashed; endpoint secrets and bot tokens are encrypted with AES-GCM.

### 14.7 Keeping the admin private

The admin pages are only needed by the people who set the service up. Alert Relay has three admin modes in the same binary:

| Mode | How | Where the admin is | Use it when |
| --- | --- | --- | --- |
| Shared (default) | `admin.listen` empty, `admin.enabled=true` | On `server.listen`, next to `/webhook/*` | Local trials, or everything already sits behind a VPN or an authenticating proxy. Startup warns when `server.listen` is not loopback. |
| Separate port | `admin.listen=127.0.0.1:8081` | Only on that listener. The public listener (`server.listen`) serves `/webhook/*`, `/healthz`, `/readyz` (and `metrics.path` if metrics share it) and answers **404** for `/login`, `/api/v1/*`, the static assets and every admin page | Recommended for production and for the first setup |
| Off | `admin.enabled=false` | Nowhere: no admin route is registered on any listener | The configuration is finished and nobody needs the pages |

The recommended setup:

1. Do the first setup privately: start with `admin.listen=127.0.0.1:8081` (Compose does this already) and open `http://localhost:8081` on the machine itself.
2. Expose only the webhook listener to the network, behind a TLS reverse proxy; the admin port stays on the loopback.
3. Reach the admin from your own computer through an SSH tunnel, `ssh -L 8081:127.0.0.1:8081 you@server`, then browse `http://localhost:8081` (use the same local port as `admin.public_url`, or set `admin.public_url`/`admin.allowed_origins` to the address you type), or through a VPN.
4. Optionally turn the admin off once everything is configured: set `admin.enabled=false` and restart. With the admin off **endpoints cannot be created or changed**, so switch it on again (and restart) when you need to change something. Webhooks, delivery, health checks and metrics keep working either way; see [15.4](#154-monitoring-without-the-admin).

Details: the admin listener has the same timeouts, security headers, access log and client-address handling as the main one, and uses the same TLS certificate when `server.tls` is set. The WhatsApp pairing routes and event stream live there too. The webhook addresses the admin shows always use `server.public_url` (the public port); when it is empty in separate mode they are derived from `server.listen`. In a container bind the admin to `0.0.0.0:8081` and publish the port on the host's loopback only, and set `admin.public_url` (or `admin.allowed_origins`) when the address you type differs from `http://localhost:<port>`. At startup one `INFO` line says where the admin is: `admin: listening on <addr>, open <url>`, `admin: shares the main listener` or `admin: disabled`.

---

## 15. Metrics, logging and health

### 15.1 Metrics

Disabled by default (`metrics.enabled=false`): then **no collectors are registered and the path answers `404`**. With `metrics.enabled=true` Prometheus text format is served at `metrics.path` (default `/metrics`) on the main listener, or only on `metrics.listen` (for example `127.0.0.1:9090`) when that is set. When `metrics.token` is set (16+ characters) scrapes need `Authorization: Bearer <token>` (`401` otherwise). Prometheus scrape example:

```yaml
scrape_configs:
  - job_name: alert-relay
    authorization: { credentials: "<metrics token>" }
    static_configs: [{ targets: ["relay.example.com:9090"] }]
```

Exported (labels are from small closed sets; there are no per-alert or per-endpoint labels):

| Metric | Labels | Meaning |
| --- | --- | --- |
| `alertrelay_webhook_requests_total` | `service`, `source`, `status` | Ingest requests by HTTP status |
| `alertrelay_webhook_auth_failures_total` | `service`, `reason` | Failed ingest authentications |
| `alertrelay_webhook_parse_errors_total` | `source`, `reason` | Bodies that could not be parsed (`invalid`, `unrecognized`) |
| `alertrelay_source_detection_total` | `outcome` | Auto-detect results (`grafana`, `alertmanager`, `ambiguous`, `fallback`, ...) |
| `alertrelay_dedupe_hits_total` | `kind` | Skipped by retry idempotency or repeat suppression |
| `alertrelay_ratelimit_rejections_total` | `scope` | Rejections by `login`, `auth_failures`, `invalid_payload`, `unknown_endpoint`, `preview` (never a valid alert) |
| `alertrelay_tags_dropped_total` | `reason` (`invalid_name`, `invalid_value`, `reserved`, `limit`) | Webhook [tags](#11a-tags) that were not used. The alert itself is always processed |
| `alertrelay_queue_depth` | `status` (`pending`, `leased`, `dead`) | Outbox rows |
| `alertrelay_deliveries_total` | `provider`, `result` | Settled delivery attempts |
| `alertrelay_delivery_retries_total` | `provider` | Retries scheduled |
| `alertrelay_dead_letters_total` | `provider`, `reason` | Rows dead-lettered |
| `alertrelay_delivery_duration_seconds` | `provider`, `result` | Histogram of send time |
| `alertrelay_render_duration_seconds` | `provider` | Histogram of render time |
| `alertrelay_render_events_total` | `event` | Render degradations (fallback template, summarised, truncated) |
| `alertrelay_queue_backend_up` | `backend` (`redis`) | 1 while Redis is reachable, 0 while the database is polled instead. Exported only with `queue.driver=redis` |
| `alertrelay_queue_backend_errors_total` | `op` (`take`, `schedule`, `ack`, `fill`, `ping`) | Failed Redis operations |
| `alertrelay_whatsapp_connection_state` | `state` | 1 for the current WhatsApp state |
| `alertrelay_whatsapp_events_total` | `event` | WhatsApp lifecycle events |
| `alertrelay_retention_deleted_total` | `table` | Rows purged by retention |
| `alertrelay_build_info` | `version`, `go_version` | Constant 1 |
| `go_*`, `process_*` | | Standard Go and process collectors |

Useful alerts: `alertrelay_queue_depth{status="dead"} > 0` for a while, `alertrelay_queue_backend_up == 0` for more than a few minutes (Redis driver), a growing `pending`, `alertrelay_whatsapp_connection_state{state="logged_out"} == 1`, rising `alertrelay_webhook_auth_failures_total`.

### 15.2 Logging

Uses Go `log/slog`. `log.format` is `text` or `json`; `log.level` is `debug`, `info`, `warn`, `error`; `log.output` is `stdout`, `stderr`, or a file path (opened for append, mode 0600; log rotation is up to you); `log.add_source` adds file and line. Every webhook request has a request id (also returned as the `X-Request-Id` header and in admin error bodies) on its log lines. Example (JSON):

```json
{"time":"2026-12-04T17:42:59+03:30","level":"WARN","msg":"http request","request_id":"01a24166-b298-7d5e-a3a3-bf2465f8edf7","method":"GET","route":"unmatched","status":404,"duration_ms":0,"bytes":19,"remote_ip":"127.0.0.1","user_agent":"curl/8.23.0","content_length":"0"}
```

`/healthz` and `/readyz` probe requests are logged at `debug` only. The embedded WhatsApp library logs at `whatsapp.log_level` (default `warn`) through the same redaction layer.

### 15.3 Health endpoints

Always available, independent of `metrics.enabled` and `admin.enabled`:

- `GET /healthz` is liveness: `200 ok` while the process serves.
- `GET /readyz` is readiness: `200 ok` when the database answers, migrations are done, the queue workers are alive, and the process is not shutting down; otherwise `503` with `not ready: <check>`. It never depends on Telegram or WhatsApp being reachable, so a logged-out WhatsApp does not make the service unready.
- `alert-relay healthcheck` calls `/healthz` on `server.listen` (loopback when it binds a wildcard address) and exits 0 or 1; the Docker `HEALTHCHECK` uses it.

### 15.4 Monitoring without the admin

Everything an operator needs to watch the service works with the admin off or on a private port.

- **Metrics on a private listener.** Set `metrics.enabled=true`, `metrics.listen=127.0.0.1:9090` (or a private interface) and, for anything that is not loopback, `metrics.token` (16+ characters, from the environment). Prometheus scrape config:

  ```yaml
  scrape_configs:
    - job_name: alert-relay
      authorization: { credentials: "<metrics token>" }
      static_configs: [{ targets: ["10.0.0.5:9090"] }]
  ```

- **The metrics that matter:** `alertrelay_queue_depth{status="dead"}` (messages that gave up; alert when above 0 for a while), `alertrelay_deliveries_total` (watch the `result` label for failures), `alertrelay_webhook_requests_total` (the `status` label shows 401, 429 and 5xx), `alertrelay_whatsapp_connection_state` (1 for the current state; a `logged_out` state needs pairing again), and `alertrelay_queue_backend_up` (Redis driver; 0 means the database is polled instead).
- **Logs.** Set `log.format=json` and read `log.output` (stdout, or a file). Messages to look for, each with `request_id` or `delivery_id` and never a message body or a secret:
  - `"msg":"delivery dead-lettered"` (level `ERROR`, with `delivery_id`, `endpoint_id`, `provider`, `reason`, a sanitised `err`): a message that gave up. `"delivery will be retried"` (`WARN`) is a failed attempt that will be tried again.
  - `"msg":"ingest authentication failed"` (`WARN`, with `reason`) for wrong webhook credentials, and `"msg":"admin login failed"` (`WARN`, with `remote_ip`) for the admin.
  - Rate limits: the access log line `"msg":"http request"` with `"status":429`; the metric `alertrelay_ratelimit_rejections_total` names the scope.
  - WhatsApp: `whatsapp disconnected, the client is reconnecting` (`WARN`), `whatsapp device was unlinked; pair again to resume sending` (`ERROR`), `whatsapp connected` (`INFO`).
  - `"msg":"configuration warning"` at startup, and the `admin:` line described in [14.7](#147-keeping-the-admin-private).

  For example: `grep '"level":"ERROR"' relay.log`, or with `jq`: `jq 'select(.msg=="delivery dead-lettered")' relay.log`.
- **Probes.** `GET /healthz` (liveness) and `GET /readyz` (readiness) are served on the public listener whatever the admin mode, and `alert-relay healthcheck` calls `/healthz` on `server.listen`. Use them for container and orchestrator probes.

---

## 16. API reference summary

The admin JSON API is under `/api/v1` and uses the same session as the web admin. It is meant for the web UI and for scripting. Unauthenticated calls get `401`. Every request that is not a `GET` needs `X-CSRF-Token` and a same-origin `Origin` header. Bodies are JSON, at most 1 MiB, unknown fields are rejected. Lists are paged with `?limit=` (1 to 200, default 50) and `?cursor=`, and answer `{"items":[...],"next_cursor":""}`. The delivery and request lists add `"total"`: how many rows match the filters in all, ignoring `limit` and `cursor` (`{"items":[...],"next_cursor":"","total":240}`). Errors share one envelope:

```json
{ "error": { "code": "validation_failed", "message": "one or more fields are invalid",
             "fields": { "match.conditions[0].value": "invalid regex: missing closing )" },
             "request_id": "01a24165-db44-7363-a8ce-6ef9df4db4c1" } }
```

Codes: `bad_request` 400, `unauthenticated` 401, `forbidden_csrf` 403, `not_found` 404, `conflict` 409, `payload_too_large` 413, `unsupported_media_type` 415, `validation_failed` 422, `template_error` 422, `rate_limited` 429, `unavailable` 503, `not_connected` 409 (WhatsApp is not paired or connected), `provider_unavailable` 502 (Telegram or WhatsApp itself failed or refused; the message is generic and never carries the upstream text), `internal` 500.

| Method and path | Purpose |
| --- | --- |
| `POST /webhook/{service}/{endpoint_id}` (also `PUT`) | **Ingest** (endpoint secret, not the admin session) |
| `GET /healthz`, `GET /readyz`, `GET {metrics.path}` | Health, readiness, metrics |
| `POST /api/v1/auth/login`, `POST .../logout`, `GET .../session` | Admin session; login returns `csrf_token` |
| `GET /api/v1/meta` | Providers (with destination field specs), sources, auth modes, dialects, limits, build |
| `GET`, `POST /api/v1/endpoints` | List, create (`201` returns the secret **once**) |
| `GET`, `PATCH`, `DELETE /api/v1/endpoints/{id}` | Read, update, delete |
| `POST /api/v1/endpoints/{id}/secret/rotate`, `.../secret/finish-rotation` | Secret rotation |
| `GET /api/v1/endpoints/{id}/setup` | URL, auth summary, per-source setup guides with snippets (`<SECRET>` placeholder) |
| `POST /api/v1/endpoints/{id}/test` | Real test message (`{"sample": "alertmanager/v4_firing"}` or `{"payload": {...}}`, optional `"tags": {"env": "staging"}` on top of the endpoint's default tags) |
| `GET`, `POST /api/v1/endpoints/{id}/rules`; `PUT .../rules/order`; `GET`, `PUT`, `DELETE .../rules/{rule_id}` | Routing rules |
| `GET`, `POST /api/v1/connections`; `GET`, `PATCH`, `DELETE .../{id}`; `PUT .../{id}/secret`; `POST .../{id}/verify` | Telegram bots |
| `GET /api/v1/destinations?service=telegram\|whatsapp&connection_id=<id>&q=<text>&refresh=1` | Destination picker ([section 10a](#10a-choosing-a-destination)); `connection_id` is required for Telegram only; answers `{"items":[{"value","kind":"contact\|group\|private\|supergroup\|channel","name","detail"}],"note","fetched_at","cached"}`, at most 500 items, groups first |
| `POST /api/v1/preview`, `POST /api/v1/templates/validate`, `GET /api/v1/templates/default` | Template tools |
| `GET /api/v1/samples`, `GET /api/v1/samples/{source}/{name}` | Example alerts |
| `GET /api/v1/deliveries`, `GET .../{id}`, `POST .../{id}/retry`, `POST .../{id}/cancel` | Delivery log and actions; the list carries `total` |
| `GET /api/v1/requests`, `GET .../{id}` | Ingest log (each row has a `tags` object; `GET /api/v1/deliveries/{id}` has the `tags` of its request); the list carries `total` |
| `GET /api/v1/dashboard?window=24h\|7d\|30d` | The numbers of the Home page (default `24h`, anything else is `422` with `fields.window`). Counts by creation or receive time since `since`: `messages` (`total`, `delivered`, `waiting` = pending + leased, `failed` = dead, `skipped` = muted + suppressed + cancelled; test messages are left out), `requests` (`total`, `accepted`, `ignored` = duplicate + suppressed + muted, `rejected` = unrecognized + invalid + rate_limited + backpressure + error), `endpoints` (`total`, `enabled`) and `alerts.received` (the alerts in those requests). Also `window`, `since`, `generated_at`. System health stays on `/system/status` |
| `GET /api/v1/system/status` | Queue (including `queue.backend`: driver, up, detail), providers, database, version, uptime |
| `GET /api/v1/whatsapp/status`; `POST .../pair`, `.../pair/cancel`, `.../logout`, `.../repair`, `.../reconnect`; `GET .../events` (SSE) | WhatsApp |

Scripting example (create a Telegram bot connection and an endpoint):

```bash
B=https://relay.example.com
curl -s -c jar -H 'Content-Type: application/json' -H "Origin: $B" \
  -d '{"username":"admin","password":"..."}' $B/api/v1/auth/login          # {"csrf_token":"..."}
CS=$(curl -s -b jar $B/api/v1/auth/session | sed 's/.*"csrf_token":"\([^"]*\)".*/\1/')
H=(-b jar -H 'Content-Type: application/json' -H "Origin: $B" -H "X-CSRF-Token: $CS")

curl -s "${H[@]}" -d '{"provider":"telegram","name":"ops-bot","secret":"<bot token>","config":{}}' $B/api/v1/connections
curl -s "${H[@]}" -d '{"name":"prod","source":"auto","service":"telegram","connection_id":"<id>",
  "destination":{"chat_id":"-1001234567890"},"auth":{"mode":"bearer"}}' $B/api/v1/endpoints
```

Test the ingest side the same way a sender does:

```bash
curl -i -X POST "$B/webhook/telegram/<endpoint id>" \
  -H 'Authorization: Bearer <secret>' -H 'Content-Type: application/json' \
  --data-binary @testdata/alertmanager/v4_firing.json                       # 202 {"status":"accepted",...}
```

---

## 17. Operations: backup, restore, upgrade, retention

### 17.1 What to back up

1. **The database**: endpoints, encrypted secrets, rules, delivery and request logs, and the WhatsApp session.
2. **The encryption keys** (`crypto.keys`), stored **separately** from the database backup. Without the right key the encrypted secrets are unreadable.
3. Your configuration file (it holds no secrets if you followed this guide).

**SQLite.** The database runs in WAL mode (`alert-relay.db` plus `-wal` and `-shm` files). The safe procedure is: stop the service, copy the database file together with any `-wal` and `-shm` files, start the service. With the `sqlite3` tool installed you can instead make an online-consistent copy: `sqlite3 /data/alert-relay.db ".backup '/backup/alert-relay.db'"`. In Docker, back up the `/data` volume (stop the container first).

**PostgreSQL.** Use `pg_dump` / your usual Postgres backup (see the PostgreSQL status note in [2.4](#24-postgresql)).

### 17.2 Restore

Stop the service, put the database file back (or restore the dump), make sure the configuration contains the **same key ids** the data was sealed with (`alert-relay secrets status` lists them), start the service. A restored WhatsApp session works without a new QR code unless the phone unlinked the device in the meantime. Messages queued at backup time are sent again after the restore.

### 17.3 Upgrade

Replace the binary or image and restart. Migrations run automatically when `database.migrate=true` (default). To control it yourself set it to `false` and run `alert-relay migrate status` (prints `schema version: N`) and `alert-relay migrate up` before starting. Take a backup first; migrations are forward only. A pending queue survives an upgrade: rows being sent when the old process stopped are released or reclaimed after `queue.lease_duration`.

### 17.4 Retention

A maintenance job runs every `retention.cleanup_interval` (15 minutes): terminal deliveries and their attempts are deleted after `retention.deliveries` (336 h = 14 days), request-log rows after `retention.requests` (14 days), raw payloads are blanked after `retention.payloads` (72 h, never longer than requests), expired sessions and old secret versions are purged, in batches of `retention.batch_size`. Set `ingest.store_payloads=false` to never store raw bodies.

### 17.5 Graceful shutdown

On `SIGINT` or `SIGTERM` the service stops accepting requests, lets running sends finish, releases rows it still holds, and exits within `server.shutdown_timeout` (default 30 s). A second signal exits immediately (exit code 130). Exit codes: 0 success, 1 startup or configuration error, 2 usage error.

---

## 18. Troubleshooting

### 18.1 What the sender sees

| Status | Cause | What to do |
| --- | --- | --- |
| `401 unauthorized` | Wrong, missing or expired secret; wrong username (basic); wrong header name; bad HMAC; stale HMAC timestamp | Copy the secret again (or create a new one). Check clock skew for HMAC. **Alertmanager drops this notification.** |
| `404 not found` | Wrong id, endpoint turned off, or the `/webhook/<service>/` segment does not match the endpoint's service (`telegram` vs `whatsapp`), or that provider is disabled | Copy the address from the endpoint page. |
| `405` | Sent with `GET` | Use `POST` (or `PUT`). |
| `413 payload too large` | Body above `ingest.max_body_bytes` | Lower `max_alerts` in the sender or raise the limit. |
| `415 unsupported media type` | Not `application/json` | Fix the sender's content type. |
| `400 invalid request` | Not valid JSON or empty | Check proxies that rewrite bodies. |
| `422 unprocessable payload` | Valid JSON that is not an alert (custom `payload` template, wrong source chosen explicitly) | Use the default payload; or choose *Auto-detect*. The body is in the ingest log. **Alertmanager drops this notification.** |
| `429 too many requests` | This client address has used up a failure, invalid-payload or unknown-endpoint budget (section 14.6). Never sent for a valid alert | Fix the credential, URL or payload; wait for `Retry-After`. |
| `503 service unavailable` | Queue full or database unavailable | See `Retry-After`; check queue depth and the database. Senders retry. |
| `500 internal error` | A bug; the log has the request id | Report it with the log line. |

### 18.2 Common problems

- **The test message fails.** Open the delivery (**See details**). `telegram 401: Unauthorized` means a wrong or revoked token; `chat not found` means a wrong chat id or the bot is not in the chat (send a message in the chat after adding the bot, then read `getUpdates`); `403` means the bot was removed or may not post. WhatsApp deliveries wait while the phone is not linked.
- **I cannot sign in, or I am signed out immediately.** Over plain HTTP the browser discards `Secure` cookies: browsers accept `Secure` cookies on `http://localhost`; for another plain-HTTP address set `admin.cookie_secure=false` (development only), or use HTTPS. Behind a proxy `403 forbidden_csrf` means the origin does not match: set `server.public_url` (admin on the main listener) or `admin.public_url` (separate admin listener) to the exact URL users open, or add it to `admin.allowed_origins`. Reaching a separate admin through an SSH tunnel on a different local port than `admin.listen` needs `admin.public_url` or `admin.allowed_origins` set to `http://localhost:<local port>`. **The admin pages answer 404:** the admin is off (`admin.enabled=false`), or it is served on `admin.listen` and not on the webhook port.
- **The service does not start.** The error lists every configuration problem as `path: reason` (run `alert-relay config check`). Typical: missing `admin.password_hash` or `crypto.keys`; `crypto.active_key_id` not in `crypto.keys`; `secret key "k1" is referenced by stored data but not configured` (add the old key back); an unknown `ALERT_RELAY_*` variable (typo); `database.path: must be unset when database.driver=postgres`.
- **`address already in use`.** Another process uses `server.listen`; change it or stop the other one.
- **Messages arrive as plain text.** Telegram rejected the markup and the relay fell back once; check your template for unbalanced tags or switch the message style to `none`.
- **The message is cut short or says "and N more".** That is the length budget at work ([9.4](#94-dialects-and-length)). Use a shorter template or split alerts with rules.
- **A template change does nothing.** Check that the endpoint does not have a rule with its own template for those alerts; the preview shows the template origin.
- **Alerts arrive late or in bursts.** Per-destination rate limits and retries delay messages; look at the queue depth. WhatsApp is deliberately slow (about one message per 4 to 6 seconds).
- **WhatsApp shows *Needs pairing* after it worked.** The phone unlinked the device, or WhatsApp invalidated the session: pair again. *Another copy of Alert Relay is using this WhatsApp link* means a second instance runs against the same session.
- **I lost the endpoint secret.** It cannot be shown again: **Create a new secret** and update the sender.
- **Where are my logs?** `log.output` (default stdout). Set `log.level=debug` temporarily; secrets stay redacted.

---

## 19. FAQ

**Which senders are supported?** Grafana (unified alerting webhook contact point, and the legacy format) and Prometheus Alertmanager (webhook receiver, payload version 4). More sources and providers can be added in code: implement the `Source` or `Provider` interface and register it (see the Source registry in `internal/source`).

**Can one endpoint send to several chats?** Use rules with `continue` and per-rule destination overrides, or create several endpoints (each with its own URL and secret).

**Do I need a public address?** Grafana and Alertmanager must be able to reach the relay. The relay needs outbound HTTPS to `api.telegram.org` (and to WhatsApp for WhatsApp).

**Is a message ever lost?** Once `202` is returned it is stored and retried until delivered, dead-lettered after `queue.max_attempts` or `queue.max_age`, or released for retry on shutdown. Alertmanager can drop notifications that got a 4xx answer. Rarely a message is delivered twice.

**Can I silence alerts for maintenance?** Yes: **Mute all alerts** on the endpoint page (1 hour to a week, or until you turn it back on), or a mute rule with conditions. Muted alerts are logged as *Muted*.

**Why does Alertmanager's "resolved" not arrive?** Check `send_resolved: true`, and that repeat suppression is not hiding it (a resolved notification is a new state and is delivered).

**Can I change the language or wording of messages?** Yes, with a template ([section 9](#9-message-templates)).

**Are secrets in the URL?** No. The URL has only the endpoint id; the secret travels in a header (or HMAC signature).

**Can I run several replicas?** No for SQLite and for WhatsApp. The queue and the WhatsApp session assume a single instance.

**Is multi-user supported?** The admin is a single configured account. The data model keeps an owner field for a future multi-user mode.

---

## 20. Known limitations

- **PostgreSQL:** verified against `postgres:16-alpine` only (the contract suite, schema parity, and the Compose smoke test); other Postgres versions and managed services (pgbouncer in transaction mode in particular, which breaks the advisory-lock single-instance guard) were not tested. WhatsApp stays single-instance per session even on Postgres.
- **WhatsApp:** pairing and sending have been exercised only against a **fake client**; **real-phone pairing and delivery have not been tested yet**. The client is unofficial and bans are possible ([section 10](#10-whatsapp-setup)); the send limits are unverified guesses; text messages only; no splitting of long messages (they are summarised); single instance per session.
- **Verification status:** `-race` was only run in the CI configuration (it needs cgo and a C compiler and is unavailable on the development machine). Nothing in this tree has been committed to version control at the time of writing. The Dockerfile and Compose files were reviewed against the code but not built or started while this guide was written; `make docker-smoke` exercises them.
- **Redis queue backend:** needs Redis 6.2 or newer; it improves claim distribution across instances, not latency (workers still take on every `queue.poll_interval`); rate limits stay per process; verified against `redis:7-alpine` only (including TLS with a private CA and a least-privilege ACL user); Redis Cluster and Sentinel are not supported (one address, one key).
- **Delivery semantics:** at least once, order best effort (a retried "firing" may arrive after a later "resolved").
- **Custom payload templates** (Grafana `payload.template`, Alertmanager `payload`) are not supported: such bodies get `422`.
- **Grafana retries:** how Grafana retries a failed webhook notification was not verified for this guide.
- **HMAC** is available for Grafana endpoints through the API only (not in the web form). Alertmanager has no HMAC.
- **Admin:** one configured account, no password change in the UI (change `admin.password_hash` and restart), no audit log.
- **Repeat suppression:** a repeat that also contains one new alert delivers only that new alert.
- **Legacy Grafana alerting** has no timestamps or fingerprints; two identical legacy notifications within `dedupe.idempotency_window` collapse into one.
- **Web UI:** requires JavaScript; some options (group and common label conditions, HMAC, other auth details) are API-only.
- **Provenance:** sender payload formats and settings were verified against the Grafana and Alertmanager documentation and source on 2026-12-04 ([PAYLOADS.md](PAYLOADS.md)); re-check them after major upgrades of either.

---

## 21. Command reference

```text
alert-relay [command] [flags]

  serve                     run the service (default)
  migrate up|status         apply pending migrations / print the schema version
  hash-password             read a password from stdin, print its argon2id hash
  gen-key                   print a new random AES-256 key (base64); hint on stderr
  secrets status|rotate     per-key counts / re-encrypt to the active key (--dry-run)
  config check              validate and print the effective config, secrets redacted
  healthcheck               GET /healthz on server.listen; exit 0 or 1
  version                   print the version
  dev seed                  DEV ONLY: seed a Telegram connection and endpoint (SQLite)
```

- `serve`, `migrate`, `secrets`, `config check` and `healthcheck` accept `--config <path>`, one `--<dotted.key>` flag per non-secret key, and `--version`. `alert-relay --help` prints the usage.
- `hash-password` and `gen-key` take no flags; they do not read the configuration.
- `secrets rotate --dry-run` changes nothing. `dev seed` takes `--chat-id` (or `ALERT_RELAY_DEV_CHAT_ID`), `--source` (`alertmanager` default, `grafana`, `auto`), `--name`, and needs `ALERT_RELAY_DEV_BOT_TOKEN` and `ALERT_RELAY_ALLOW_DEV=1` (refused otherwise; never set it in production).
- Exit codes: 0 success, 1 error, 2 usage error, 130 forced exit on a second signal.
- `make` targets: `help build run dev dev-full dev-seed dev-demo dev-demo-reset dev-demo-full dev-infra-up dev-infra-down dev-infra-reset fix test test-pg test-race fuzz lint vuln sec fmt fmt-check tidy tidy-check docs-check check docker-build docker-smoke compose-up compose-up-sqlite compose-down tools clean` (`make help` describes each).

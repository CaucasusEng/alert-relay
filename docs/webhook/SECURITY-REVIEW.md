# Security review (T5.1)

Reviewer: QA agent acting as security reviewer. Scope: the whole implementation as it stands in the working tree (ingest, auth, admin API, web UI, secrets, queue, providers, render, SQLite store, deploy, CI). Method: read the code (not the plan), then prove or disprove with tests in `test/security/`. No production code was changed. All credentials in tests are fake.

Not reviewed: the Postgres store (`internal/store/postgres` contains only `doc.go`, so none of its SQL exists yet) and the real WhatsApp network behaviour (no client available). Docker was not available, so file modes inside the image were reasoned from the Dockerfile, not observed.

## Summary

| Severity | Count | IDs |
| --- | --- | --- |
| Critical | 0 | |
| High | 0 | |
| Medium | 5 | F-01, F-02, F-03, F-09, F-11 |
| Low | 7 | F-04, F-05, F-06, F-08, F-10, F-12, F-14 |
| Info | 3 | F-07, F-13, F-15 |

No finding gives an unauthenticated attacker access to data, secrets or the ability to send messages. The medium findings are availability problems (F-01, F-02, F-03), data-at-rest hardening (F-09) and supply chain (F-11).

Tests named `TestFinding*` assert the current, vulnerable behaviour: they pass today and must be inverted when the finding is fixed.

Run: `CGO_ENABLED=0 go test -count=1 ./test/security/` (about 27 s, one test waits for a 15 s SSE heartbeat; `-short` skips the two timing tests).

## Tooling results

* `govulncheck ./...` (CGO_ENABLED=0): **No vulnerabilities found.**
* `gosec -quiet ./...`: 3 issues, 186 files, 33,988 lines, all non-issues:
  * G404 `internal/queue/limiter.go:70` math/rand/v2 for retry jitter (load spreading, not a security control). gosec ignores the `//nolint:gosec` there; an `#nosec G404` comment would silence it.
  * G101 `internal/httpapi/web/webtest/fake.go:38` hard-coded test string.
  * G304 `internal/source/sourcetest/guide.go:56` test helper reading a golden file.
* Existing `#nosec` uses reviewed and justified: `commands.go:67` (healthcheck to the local listener with `InsecureSkipVerify`, loopback or wildcard host only), `config/validate.go:114`, `logging.go:111`, `run.go:196`.

## What is fine (verified, not assumed)

Each item names the test or the code that shows it.

1. Ingest authentication: secrets are compared as SHA-256 digests with `subtle.ConstantTimeCompare`, every valid secret is always evaluated, username and password are both always checked (`auth/verify.go:43-118`). Missing, ambiguous (duplicate header) and malformed credentials are rejected (`TestBearerAndBasicComparisons`). Timing was reviewed from the code only; no statistical timing test was run.
2. Order of checks: 404 before auth, per-IP throttle before secret work, header auth before the body is read, content-type and size next (`handler.go:69-190`). `TestIngestRejectsBadFramingBeforeParsing` shows 413 for declared and chunked oversize bodies, 415 for a wrong content type, and 401 (not 413/415) when unauthenticated.
3. The four 404 causes (unknown id, malformed id, wrong service, disabled endpoint) return byte-identical bodies (`TestIngestNotFoundCausesAreIndistinguishable`).
4. Gzip: `Content-Encoding` is ignored, nothing is decompressed, a 200 MiB gzip bomb (about 200 KiB on the wire) gets a 4xx in well under 2 s. Hostile JSON (900,000 `[`, 150,000-deep objects, 40,000 alerts) never produces a 5xx and never takes more than 5 s.
5. HMAC: signature over the raw body or `timestamp:body`, hex length checked, replay window checked after the signature, timestamp parsed strictly (digits only, at most 18), overflow-safe skew (`TestHMACVerification`: old, future, swapped, huge, negative, hex timestamps all fail). Rotation overlap works end to end through the admin API: both secrets valid during the grace period, old one dead after finish-rotation, zero grace revokes at once (`TestSecretRotationOverlap`).
6. Client IP: with no trusted proxy the forwarding headers are never read; with trusted proxies the right-most untrusted hop wins, garbage stops the walk, IPv4-mapped IPv6 is normalised (`TestClientIPResolver`). Spoofed `X-Forwarded-For` and `X-Real-Ip` do not reset the ingest failure throttle or the login limiter (`TestIngestFailureThrottleIgnoresSpoofedForwardedFor`, `TestLoginLimiterIgnoresSpoofedForwardedFor`).
7. Admin session: 256-bit token, only its SHA-256 is stored, cookie `__Host-` prefixed with Secure, HttpOnly, SameSite=Strict, Path=/, no Domain (`TestLoginCookieAttributes`). Login fixation is handled: a supplied cookie is revoked and a new token issued; logout deletes the row so the old cookie fails (`TestSessionLifecycle`). Changing `admin.password_hash` revokes every session at the next start (`TestPasswordHashChangeRevokesSessions`, `app/wiring.go:225-250`). Login failures are uniform for wrong password and unknown user.
8. CSRF: 20 mutating routes were each hit with 12 forged variants (no token, wrong token, empty token, foreign / null / suffixed / userinfo / sibling-port origin, cross-site and same-site fetch metadata without Origin, foreign Referer) and anonymously: always 403, resp. 401, and nothing changed (`TestCSRFOnEveryMutatingRoute`, `TestOriginCheckerMatrix`). Every `/api/v1` route, including unknown paths, and every page requires a session (`TestAdminAPIRequiresSessionEverywhere`).
9. Response headers: CSP `default-src 'none'; script-src 'self'; style-src 'self'; frame-ancestors 'none'` without unsafe-inline or unsafe-eval on every response including 404s and webhook errors, nosniff, no-referrer, `Cache-Control: no-store` on pages and API, no CORS headers, preflight gets nothing (`TestSecurityHeaders`).
10. Web UI: no `innerHTML`, `outerHTML`, `insertAdjacentHTML`, `document.write` or `eval` anywhere in `static/*.js` (grep). Server data goes through `textContent` or text nodes. The Telegram message bubble parses with `DOMParser` (inert) and rebuilds an allow-listed set of elements; `href` only for http(s), `rel=noopener noreferrer`. Pages are `html/template` shells; the static server resolves names through an in-memory map, so there is no path traversal.
11. Secrets at rest and in output: AES-256-GCM, random 96-bit nonce per seal (5,000 seals, no repeat), AAD binds table, column and row id so blobs cannot be moved between rows, every bit flip and truncation is detected, errors carry no detail, old keys stay readable for rotation (`TestAESGCMEnvelope`, `TestKeyRotationKeepsOldKeysReadable`). `secrets.Secret` prints `[REDACTED]` in every format and in JSON. After a full session (seed, webhook, login, wrong-secret attempt) neither the bot token, the endpoint secret, the admin password, the session cookie, the CSRF token nor the hash appears in the SQLite file (+WAL) or in the log, and no read API returns them (`TestSecretsAbsentFromDatabaseFileAndLogs`, `TestReadAPIsNeverReturnSecrets`). Bot-token-bearing `*url.Error` values are dropped before logging (`provider/telegram/sanitize.go`); WhatsApp library log lines are scrubbed (`whatsapp/logger.go`).
12. SQL: every query in `store/sqlite` binds values; the only concatenation is constant column lists and constant `WHERE` fragments joined with `AND` (`outbox.go:386`, `requests.go:95`, `connections.go:84`, `endpoints.go:99`). Hostile `cursor`, filter, `limit` and path values never widen a result set or cause a 5xx (`TestSQLInjectionAndCursorTampering`). The store is single-tenant (`DefaultOwnerID`), so there is no cross-user IDOR surface today; every endpoint, rule, connection and delivery route sits behind the one admin session.
13. SSRF: no code path fetches a user-controlled URL. The only outbound HTTP is the Telegram client, whose base URL is operator configuration (https, or http only for loopback, no userinfo/query) and which never follows redirects (`telegram/provider.go:107`). Templates, previews and setup guides do not fetch anything. The setup/preview URL falls back to the request Host only when `public_url` is empty, which only affects the admin's own response.
14. Template sandbox: `text/template` with `call`, `template`, `define`, `block`, reserved names and nesting deeper than 3 rejected statically; the data type has no methods (enforced by a reflect test in `render`), so method calls fail; `printf` is restricted (verbs, 3-digit widths); string-growing helpers are capped at 256 KiB; every loop body spends a step and checks the deadline (200,000 steps, 500 ms); output is capped at 64 KiB; `dateIn` rejects path-like zone names (`TestSandboxRejectsForbiddenConstructs`, `TestSandboxDataHasNoMethodsOrSecrets`, `TestSandboxResourceBounds`). Alert data is never used as template source. Parsed templates are shared in an LRU but cloned and rebound per render, so executions cannot see each other.
15. Output escaping: Telegram HTML escapes `& < > "` and a hostile label cannot add a tag or break out of `href`; MarkdownV2 escapes all 19 special characters (and uses the right smaller sets inside code and link URLs); `link` only emits http(s) URLs without control characters and degrades to plain text for `javascript:`, `data:`, `tg://`, `file:` and protocol-relative URLs in all three dialects (`TestHTMLDialectEscapesAlertData`, `TestMarkdownV2EscapesEverySpecialCharacter`, `TestLinkHelperRejectsDangerousSchemes`, `TestHTMLLinkAttributeBreakout`). `raw` on non-literals is allowed but linted.
16. Load shedding: the per-endpoint bucket answers 503 + Retry-After after its burst, a full queue answers 503 + Retry-After and the backlog stays near `queue.max_depth` (`TestPerEndpointRateLimitSheds`, `TestQueueBackpressureSheds`). Rejected 401/404/413/415 requests write nothing to the database. Server read/write/idle timeouts are set. The limiter table is capped at 100,000 keys (but see F-01). The WhatsApp SSE has a stream cap and a shutdown hook.
17. Deploy: distroless `static-debian12:nonroot`, `USER 65532`, static binary, `/data` owned by 65532, `HEALTHCHECK` without a shell; compose drops all capabilities, sets `no-new-privileges`, publishes on 127.0.0.1 by default, requires `ADMIN_PASSWORD_HASH` and `CRYPTO_KEY_K1` with no fallback; `.dockerignore` and `.gitignore` exclude `.env`, databases and local configs; `ci.yml` has `permissions: contents: read` at top level.

## Findings

### F-01 Medium: the shared limiter scans every key under its lock when full, and IPv6 clients are keyed per address

* Where: `internal/ratelimit/keyed.go:71-117` (`get`, `makeRoom`, `evictLocked`), `internal/httpapi/middleware/clientip.go:80-85` (`normalizeIP` keeps the full address). Used by the login limiters (`adminauth/service.go`: per-IP, global, per-username) and the ingest failure throttle.
* Exploit: `POST /api/v1/auth/login` needs only a same-host `Origin` header and no credentials, and every request from a new source address creates a limiter key. From one IPv6 /64 an attacker owns 2^64 addresses. After 100,000 requests the table is full; from then on every request from a new address runs `evictLocked` (a full pass over 100,000 entries) and, when nothing is idle, a second full pass in `makeRoom`, holding the limiter mutex. Measured: 0.37 microseconds per new key below the cap, 9.7 ms per new key at the cap (x26,000). At about 100 new addresses per second one core is saturated and the admin login limiter (and the per-username limiter, filled with random usernames) is unavailable to everybody. The ingest failure throttle is a separate instance, but its `Peek` in every webhook request takes the same kind of lock, so it is hit too if the attacker knows any live endpoint id (a failed auth from a new address inserts a key). A /64 also gives the attacker a fresh per-IP budget on every attempt, so the per-IP limits do not apply to IPv6 attackers (per-username and global limits still cap password guessing).
* Fix: aggregate IPv6 to /64 (or /56) before keying; replace the O(n) scans with an O(1) structure (intrusive LRU list or time-ordered ring) so inserts never walk the map; evict at most a few entries per insert; cap lock hold time.
* PROVED: `TestFindingKeyedLimiterEvictionCost`. Owner: `ratelimit`, `httpapi/middleware`.

### F-02 Medium: anyone can lock the admin out of the login form

* Where: `internal/adminauth/handlers.go:74-86` (per-username `FailureThrottle` keyed on the submitted username only, checked before the credential check), `internal/ratelimit/wrappers.go:21-38`; also the global bucket (6x the per-IP rate, `service.go` `GlobalLoginFactor`).
* Exploit: five wrong passwords for the username `admin` from any addresses (or from one address within its own budget) block that username for everybody, including the correct password, which gets 429 until a token refills (one per 12 s at the default 5/min). Repeating one attempt every 12 s holds the lock indefinitely. Separately, 30 failed attempts per minute spread over six addresses exhaust the global bucket and block every login.
* Fix: key the failure counter on (username, client address) or add progressive delay instead of a hard block; let a request from an address with a recent successful login bypass the username throttle; alert on sustained lockouts; keep the global bucket but do not let unauthenticated traffic drain a budget that blocks valid credentials.
* PROVED: `TestFindingAdminLockoutByUsername`. Owner: `adminauth`, `ratelimit`.

### F-03 Medium: unknown webhook ids are free: no throttle, one database read each, cache churn

* Where: `internal/httpapi/ingest/handler.go:85-110` (lookup happens before the throttle, and `Fail` is only called on an auth failure), `handler.go:310-325` (`plausibleID` accepts any 1-128 characters from `[A-Za-z0-9_-]`, real ids are exactly 32 lowercase hex), `ingest/cache.go:124-141` (`storeLocked`: negative entries for attacker-chosen ids, up to 10,000, with a full pass over the map under the cache mutex per insert once full, then an arbitrary eviction that can drop live endpoints and their decrypted secrets).
* Exploit: an unauthenticated client sends random ids at full speed. Measured on one sequential client: 3,700 requests per second, none throttled, each a SQLite read plus a cache insert. When the 10,000-entry cache is full each insert walks it while holding the lock every legitimate webhook also needs, and evicts a random entry, so real endpoints are reloaded and re-decrypted from the database repeatedly.
* Fix: reject ids that are not exactly 32 lowercase hex before any lookup; count 404s of well-formed ids against the per-IP budget (and answer 429 when it is spent); do not cache negatives beyond a small bounded set, or use a Bloom filter of known ids refreshed on write; make eviction O(1) and never evict positive entries for negative ones.
* PROVED (throttling and cost): `TestFindingUnknownIdsAreNeverThrottled`. The cache lock cost is from reading the code. Owner: `httpapi/ingest`.

### F-09 Medium: database files are created with default modes, and WhatsApp session material is not under the AES-GCM box

* Where: `internal/store/sqlite/sqlite.go:178` (plain `sql.Open`, no mode set; grep finds no `Chmod`, `0o600` or `umask` for the database), `deploy/Dockerfile` (`/data` created 0755, no `umask`). The WhatsApp provider keeps its device keys in the same database through whatsmeow's own tables, which are plain.
* Exploit: anyone who can read the database file or its volume (another container sharing the volume, a host user on a bind mount, a leaked backup) can copy the WhatsApp linked-device keys and send as the paired account. Bot tokens and endpoint secrets are safe (sealed), the WhatsApp session is not, and the default mode (0644 under a normal umask) does not stop a second reader.
* Fix: create the directory 0700 and the files (db, `-wal`, `-shm`) 0600 (set `umask 077` in the entrypoint or pre-create and chmod before opening), document that the volume must be private, and state in the docs that the WhatsApp session is only as protected as the file. Optionally encrypt the whatsmeow store with a wrapping layer.
* Not proved by a test (file modes on Windows and inside a container could not be observed). Owner: `store/sqlite`, `deploy`.

### F-11 Medium: supply chain in CI

* Where: `.github/workflows/whatsmeow-bump.yml:13-36`: the job has `contents: write` and `pull-requests: write`, checks out with persisted credentials, then runs `go get go.mau.fi/whatsmeow@latest` and `go test ./...`, which executes whatever the newest upstream version (and its dependencies) contains, with that token available in the runner. Every workflow uses third-party actions by mutable tag (`actions/checkout@v4`, `actions/setup-go@v5`, `golangci/golangci-lint-action@v8`, `peter-evans/create-pull-request@v7`, `actions/upload-artifact@v4`).
* Exploit: a compromised upstream release, a typo-squatted transitive dependency, or a moved action tag runs code that can push to the repository or open pull requests with the workflow token.
* Fix: split the job: one read-only job (`contents: read`, `persist-credentials: false`) does `go get`, build and test and uploads the diff of `go.mod`/`go.sum` as an artifact; a second job with the write permissions only applies that diff and opens the PR without running third-party code. Pin every action to a full commit SHA (Dependabot can update them). Pin the Docker base images by digest too.
* Not testable here; from reading the workflows. Owner: `.github`, `deploy`.

### F-04 Low: the public dev credentials are accepted on any listener, and `dev seed` ships in the production binary

* Where: `deploy/config.dev.yaml:38,44` (bcrypt hash of `dev-password`, AES key `alert-relay-dev-only-key-000000!`, both published in the repository); no check in `internal/config` rejects them (grep); `cmd/alert-relay/devseed.go`.
* Exploit: someone who copies the dev config to a server and changes `server.listen` to a public address ships an admin account with a known password and a known encryption key. `alert-relay dev seed` can write an endpoint and a connection into a production database for anyone with shell access.
* Fix: refuse the known dev hash and key (compare digests at startup) unless `server.listen` is loopback; gate `dev seed` behind a build tag or a `ALERT_RELAY_ALLOW_DEV=1` check that is not set in the image.
* Not proved by a test. Owner: `config`, `cmd`.

### F-05 Low: the per-IP ingest failure throttle locks out an innocent sender that shares the address

* Where: `handler.go:121` (checked before any secret work, so even the correct secret gets 401), `middleware/clientip.go` (no trusted proxies means the peer address).
* Exploit: behind a reverse proxy with `server.trusted_proxies` left empty (the shipped example default is `[]`), every client has the proxy's address, so 30 bad requests per minute from anyone block Alertmanager or Grafana for everyone. Behind a NAT a noisy neighbour does the same. Needs a live endpoint id.
* Fix: key the throttle on (endpoint id, address) so a sender with a valid secret on another endpoint is unaffected; warn at startup when requests arrive with `X-Forwarded-For` from a peer that is not trusted; document `trusted_proxies` next to the compose file.
* PROVED: `TestIngestFailureThrottleIgnoresSpoofedForwardedFor` (correct secret refused once the budget is spent). Owner: `httpapi/ingest`, `deploy`.

### F-06 Low: HMAC endpoints have no replay protection unless a timestamp header is configured

* Where: `internal/auth/verify.go:170-217` (the freshness check only runs when `TimestampHeader` is set; Grafana's default signature covers the body only).
* Exploit: an attacker who captured one signed request (proxy logs, a TLS-terminating middlebox) can replay it at any later time. The 2-minute idempotency and repeat windows suppress an immediate replay, but after they lapse the old alert is delivered again as a new message.
* Fix: require a timestamp header for HMAC endpoints (or warn in the admin UI and API when it is empty); optionally keep a short-lived cache of seen signatures for the replay window.
* PROVED: `TestHMACVerification` (a plain signature still verifies ten years later). Owner: `auth`, `service` (endpoint validation).

### F-08 Low: the WhatsApp pairing event stream outlives the admin session

* Where: `internal/httpapi/admin/whatsapp/handler.go:328-411` (the session is checked once by `Require` at connect; the loop never re-checks and the server write deadline is cleared).
* Exploit: after logout, session expiry, idle timeout or an admin password change, an already open `/api/v1/whatsapp/events` connection keeps receiving status and QR frames until the browser disconnects. The impact is small (the stream only shows pairing state), but it contradicts the guarantee that logout ends access.
* Fix: look the session up again on each poll tick (every second) and close the stream when `Authenticate` fails; also close all streams of a session when it is deleted.
* PROVED: `TestFindingSSEOutlivesLogout`. Owner: `httpapi/admin/whatsapp`.

### F-10 Low (unverified): the WhatsApp escaper may not neutralise formatting

* Where: `internal/render/dialect.go:155-185`. The escaper inserts U+200B after a marker. Output for `*bold* _it_ ~s~` is `*<ZWSP>bold*<ZWSP> _<ZWSP>it_<ZWSP> ~<ZWSP>s~<ZWSP>`.
* Concern: the opening marker is followed by U+200B and then a non-space character, and the closing marker follows a letter. Clients that treat U+200B as an ordinary character would still render bold or italic, so an alert label could still inject formatting (cosmetic, but it can make a message look like system text). WhatsApp's client behaviour could not be tested here.
* Fix: put the ZWSP before the marker as well, or between the marker and the neighbour on both sides, or replace the markers with look-alike characters, and verify on a real client.
* Pinned by `TestWhatsAppEscaperOutputIsPinned`; effect not proved. Owner: `render`.

### F-12 Low: open redirect after login

* Where: `internal/httpapi/web/static/login.js:8-13`. `next` must start with `/`, must not start with `//` and must not contain a backslash, but browsers delete tab and newline characters while parsing a URL.
* Exploit: `https://relay.example/login?next=/%09/evil.example` passes the check (`charAt(1)` is a tab), and after a successful login `location.href = "/\t/evil.example"` resolves to `http://evil.example/`. Verified with the WHATSWG URL parser: `new URL("/\t/evil.com", "http://localhost:8080").href` returns `http://evil.com/` (same for `\n`). A phishing page that mimics the relay then asks the freshly logged-in admin to "sign in again".
* Fix: parse `next` with `new URL(n, location.origin)` and accept it only when `url.origin === location.origin`, then redirect to `url.pathname + url.search`; also reject any control character.
* PROVED with the URL parser output above (the check is client-side JavaScript, so there is no Go test). Owner: `httpapi/web`.

### F-14 Low: insecure deployment defaults

* Where: `deploy/docker-compose.yml:37,42` (`COOKIE_SECURE` defaults to `false`, `PUBLIC_URL` to `http://localhost:8080`); `config/validate.go` `Warnings()` (metrics without a token on the main listener is only a warning); HSTS is opt-in (`server.hsts`, default false, confirmed by `TestSecurityHeaders`).
* Exploit: a deployment behind TLS that copies the compose file keeps a non-`__Host-` session cookie without the Secure flag; an operator who enables metrics without a token publishes queue sizes and build info.
* Fix: default `COOKIE_SECURE` to true in compose (document the plain-HTTP override as dev-only), derive `cookie_secure` from an `https` `public_url`, refuse `metrics.enabled` without `metrics.token` unless a separate `metrics.listen` is set.
* Owner: `deploy`, `config`.

### F-07 Info: 404 versus 401 reveals whether an id is live

A live, enabled endpoint of the right service answers 401 to a wrong secret, everything else 404. With 128-bit random ids this is not guessable; it only matters for ids that leak (proxy logs, screenshots, access logs record the id). Mitigation is F-03's per-IP budget on 404s. PROVED: `TestIngestNotFoundCausesAreIndistinguishable`.

### F-13 Info: the Origin check does not enforce the scheme when the host matches

`middleware/origin.go` accepts `http://relay.example.com` when the request Host is `relay.example.com`, even if `public_url` is https. Harmless while the cookie is Secure and `__Host-` prefixed (the browser would not send it over http). PROVED: `TestOriginCheckerMatrix`. Fix: when `public_url` is set, require an exact scheme and host match.

### F-15 Info: smaller observations

* `ingest.store_payloads` defaults to true: alert bodies (labels and annotations may carry credentials or personal data) are kept in clear for 72 h and shown in the admin UI. Consider a default of false or a redaction pass.
* The secret hint is the last 4 characters of the 43-character secret (`service.go:154`), 24 of 256 bits. Harmless, but a fixed marker such as `...rotated 2026-12-04` would leak nothing.
* Secrets travel in environment variables in the compose file (`docker inspect` shows them); support `_FILE` variants or Docker secrets.
* There is no cap on concurrent connections and no explicit `MaxHeaderBytes` (Go's default 1 MiB applies).
* The WhatsApp SSE cap (5) is global, so one logged-in session can hold all slots.
* bcrypt only uses the first 72 bytes of a password; if bcrypt hashes are supported long-term, document the limit or prefer argon2id.
* The Postgres variant in `deploy/docker-compose.yml` connects with `sslmode=disable`; acceptable on the private compose network, wrong if the database moves off-host.

## Test index

| File | Covers |
| --- | --- |
| `test/security/ingest_test.go` | 404 uniformity, framing and size limits, gzip bomb, hostile JSON, throttle and XFF, unknown-id flood (F-03), client IP resolver, HMAC, bearer/basic, rotation overlap, limiter cost (F-01) |
| `test/security/admin_test.go` | cookie flags, login uniformity and limiter, lockout (F-02), session lifecycle, hash change, CSRF on 20 routes, origin matrix, auth everywhere, headers, secrets in read APIs, SQL injection and cursors |
| `test/security/secrets_test.go` | AES-GCM nonce, AAD, tamper, rotation, `Secret` printing, error sanitising, database file and log canary |
| `test/security/render_test.go` | sandbox, resource bounds, HTML, MarkdownV2, WhatsApp, link helper |
| `test/security/dos_test.go` | per-endpoint rate limit, queue backpressure |
| `test/security/sse_test.go` | SSE outlives logout (F-08) |

Lint: `golangci-lint run ./test/security/...` reports 0 issues.

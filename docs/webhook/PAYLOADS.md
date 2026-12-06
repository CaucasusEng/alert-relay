# Webhook payload reference (verified)

Verification date: 2026-12-04. Method: official docs plus Go source of the sender. Where a fact is not covered by
either, it is marked **UNVERIFIED**. Nothing here is taken from memory alone.

Sources used:

| Short name | URL |
| --- | --- |
| G-DOC | https://grafana.com/docs/grafana/latest/alerting/configure-notifications/manage-contact-points/integrations/webhook-notifier/ (rendered as Grafana v13.3 "latest") |
| G-SRC-WH | https://github.com/grafana/alerting/blob/main/receivers/webhook/v1/webhook.go (`webhookMessage`, `Notify`, `truncateAlerts`) |
| G-SRC-CFG | https://github.com/grafana/alerting/blob/main/receivers/webhook/v1/config.go (settings keys, restricted headers, "New in" comments) |
| G-SRC-DATA | https://github.com/grafana/alerting/blob/main/templates/template_data.go (`ExtendedData`, `ExtendedAlert`, `extendAlert`, URL generators) |
| G-SRC-HMAC | https://github.com/grafana/alerting/blob/main/http/hmac.go |
| G-SRC-HTTP | https://github.com/grafana/alerting/blob/main/http/client.go (User-Agent `Grafana`, Content-Type) |
| G-SRC-TPL | https://github.com/grafana/alerting/blob/main/templates/default_template.go (default title and message) |
| G-TEST | https://github.com/grafana/alerting/blob/main/receivers/webhook/v1/webhook_test.go (real expected JSON, used to confirm `values: null`, per-alert `orgId`) |
| G-LEGACY | https://github.com/grafana/grafana/blob/v10.4.0/pkg/services/alerting/notifiers/webhook.go (legacy alerting, tag v10.4.0) |
| AM-DOC | https://prometheus.io/docs/alerting/latest/configuration/#webhook_config |
| AM-SRC-WH | https://github.com/prometheus/alertmanager/blob/v0.35.1/notify/webhook/webhook.go (and `config.go` in the same dir) |
| AM-SRC-TPL | https://github.com/prometheus/alertmanager/blob/v0.35.1/template/template.go (`Data`, `Alert`) |
| AM-SRC-UTIL | https://github.com/prometheus/alertmanager/blob/v0.35.1/notify/util.go (User-Agent, `Retrier`, `GetTemplateData`) |
| AM-SRC-ALERT | https://github.com/prometheus/alertmanager/blob/v0.35.1/alert/alert.go (`Alerts()` zeroes `EndsAt` for unresolved alerts) |

Latest Alertmanager release at verification time: v0.35.1 (2026-11-24).

---

## 1. Grafana Unified Alerting webhook contact point

HTTP request: `POST` (default) or `PUT` (setting `httpMethod`), `Content-Type: application/json` (overridable through
extra headers), `User-Agent: Grafana` (not overridable: `User-Agent` is in the restricted header list).
Sources: G-DOC "Optional settings", G-SRC-CFG, G-SRC-HTTP.

(`GET` exists in the sender code path, `ForkedSender`, but the UI schema only offers POST and PUT. Treat GET as
irrelevant.)

### 1.1 Top-level fields

Struct: `webhookMessage` embeds `ExtendedData` (G-SRC-WH, G-SRC-DATA). Order below is Go `encoding/json` field order.

| Field | JSON type | Presence | Notes / source |
| --- | --- | --- | --- |
| `receiver` | string | always | Contact point name. G-DOC |
| `status` | string | always | `firing` or `resolved`. Computed over the alerts actually included (after `maxAlerts` truncation). G-DOC, G-SRC-WH |
| `alerts` | array of alert | always | See 1.2. G-DOC |
| `groupLabels` | object string->string | always | G-DOC. May be `{}` |
| `commonLabels` | object string->string | always | Computed over included alerts only (G-SRC-WH: data built after truncation) |
| `commonAnnotations` | object string->string | always | Same |
| `externalURL` | string | always | Grafana base URL (`root_url`). G-DOC |
| `appVersion` | string | **optional** (`omitempty`) | In `ExtendedData` struct only; not in G-DOC. Whether the webhook payload ever carries it is UNVERIFIED |
| `version` | string | always | Hard-coded `"1"` (G-SRC-WH). Type is a string, not a number |
| `groupKey` | string | always | `notify.ExtractGroupKey(ctx).String()`. Format is `<route key>:<group labels>` as produced by the embedded Alertmanager dispatcher. The exact route-key text for Grafana's auto-generated routes is UNVERIFIED |
| `truncatedAlerts` | number (int) | always | Count of alerts dropped by `maxAlerts`; `0` when none. The outer struct field shadows `ExtendedData.TruncatedAlerts *int`, so it is always emitted |
| `orgId` | number (int64) | always | Grafana org id. G-DOC type "number" |
| `title` | string | always | Templated; default `{{ template "default.title" . }}`, e.g. `[FIRING:1] HighCPU (Infrastructure web-01 critical)` |
| `state` | string | always | `alerting` if any included alert is firing, else `ok`. G-DOC, G-SRC-WH |
| `message` | string | always | Templated; default is the `**Firing** ... **Resolved** ...` plain text list (G-SRC-TPL) |

Not emitted as JSON: `Vars` (`json:"-"`); only reachable from custom payload templates.

### 1.2 Per-alert fields

Struct `ExtendedAlert` (G-SRC-DATA). Field order as emitted:

| Field | JSON type | Presence | Notes |
| --- | --- | --- | --- |
| `status` | string | always | `firing` / `resolved` |
| `labels` | object string->string | always | "Private" labels are stripped by `removePrivateItems` (the internal `__alert_rule_uid__` label is the one read into `ruleUID`; the exact private-name rule inside `removePrivateItems` is UNVERIFIED, but the silence URL generator skips names that start and end with `__`) |
| `annotations` | object string->string | always | Private (internal) annotations used to derive `orgId`, `dashboardURL`, `panelURL`, `values`, `valueString` are stripped from the output (`removePrivateItems`); their literal names are UNVERIFIED here |
| `startsAt` | string RFC 3339 | always | Go `time.Time` |
| `endsAt` | string RFC 3339 | always | `0001-01-01T00:00:00Z` while not resolved (G-DOC: "default value when not resolved is 0001-01-01T00:00:00Z") |
| `generatorURL` | string | always | Link to the rule in Grafana. May be `""` (G-TEST). `orgId=<n>` query param is appended when org id is known |
| `fingerprint` | string | always | Hex label fingerprint (16 hex chars in G-TEST) |
| `silenceURL` | string | always | `<externalURL>/alerting/silence/new?alertmanager=grafana&matcher=...&orgId=<n>`. `""` only when `externalURL` is empty/unparseable |
| `dashboardURL` | string | always (may be `""`) | Non-empty only if the rule has a dashboard UID annotation. Form `<ext>/d/<uid>?from=<ms>&orgId=<n>&to=<ms>` |
| `panelURL` | string | always (may be `""`) | `dashboardURL` plus `&viewPanel=<panelId>`; needs a panel id annotation and a dashboard |
| `ruleUID` | string | **optional** (`omitempty`) | From the private `__alert_rule_uid__` label. Not in G-DOC; present in code |
| `values` | object string->number, or `null` | always | `map[string]float64`; JSON `null` when empty (G-TEST), keys are query/expression RefIDs (e.g. `B`, `C`). G-DOC calls it "object" |
| `valueString` | string | always | Human readable values, `""` when none. Present in code (`// TODO: Remove in Grafana 10` and later `Remove in Grafana 12` comments, still emitted in main) but **absent from G-DOC**; treat as deprecated but tolerate |
| `imageURL` | string | **optional** (`omitempty`) | Screenshot URL; documented in G-DOC. Only when images are enabled and stored |
| `embeddedImage` | string | **optional** (`omitempty`) | In struct only; UNVERIFIED when it appears in webhook payloads |
| `orgId` | number | **optional** (`*int64`, `omitempty`) | Per-alert org id. Not in G-DOC; present in G-TEST expected output |
| `enrichments` | JSON (raw) | **optional** (`omitempty`) | `ExtraData json.RawMessage`; applied by `ApplyExtraData`. Content shape UNVERIFIED |

Unknown additional fields must be tolerated: the struct changes between Grafana releases.

### 1.3 Webhook settings (contact point options)

From G-DOC and G-SRC-CFG. JSON keys are the provisioning keys.

| Setting (JSON key) | Meaning | Since |
| --- | --- | --- |
| `url` | Required. Templated (`tmpl(url)`); `grafana://noop` skips sending | n/a |
| `httpMethod` | `POST` (default) or `PUT` | n/a |
| `username` / `password` | HTTP Basic auth, sent as `Authorization: Basic base64(user:pass)` | n/a |
| `authorization_scheme` / `authorization_credentials` | `Authorization: <scheme> <credentials>`; scheme defaults to `Bearer` when credentials set and scheme empty | "New in 9.1" (G-SRC-CFG comment) |
| `headers` (UI: "Extra Headers") | Custom request headers (string->string). Restricted headers are rejected on save: `Host`, `Accept-Encoding`, `Accept-Charset`, `Content-Encoding`, `Content-Length`, `Authorization`, `User-Agent`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Trailer`, `TE`, `Proxy-Authorization`, `Proxy-Authenticate`, `Cookie`, `Set-Cookie`, `Referer`, `Origin`, `X-Forwarded-For`, `X-Real-IP`, `Via`, `Forwarded`, `Expect`, `Keep-Alive`, `Date`, `Max-Forwards`. `Content-Type` can be overridden | "New in 12.0" (G-SRC-CFG); first documented in v12.0 docs |
| `maxAlerts` | Max alerts per notification; `0` = no limit; stored as string/number (`OptionalNumber`) | "New in 8.0" |
| `title` / `message` | Templated `title` and `message` fields of the payload | "New in 9.3" |
| `payload.template` / `payload.vars` | Custom payload: replaces the entire body; `title`/`message` ignored; vars available as `.Vars.<key>` | "New in 12.0"; "not yet generally available in Grafana Cloud" (G-DOC) |
| `tlsConfig` | CA cert, client cert/key, `insecureSkipVerify` | n/a |
| `hmacConfig` | HMAC signing, see 1.4 | first documented in v12.0 docs (v11.6 docs lack it) |
| OAuth2 settings | Token URL, client id/secret, scopes, endpoint params; takes precedence over Basic and Authorization header | documented in G-DOC; exact key names UNVERIFIED |

Rules: Basic auth and Authorization header are mutually exclusive ("only 1 is permitted", G-SRC-CFG). The webhook `url`
is stored in plain text, so secrets belong in the auth fields (G-DOC caution).

**Provisioning file keys (verified 2026-12-04 against the Grafana file-provisioning docs, https://grafana.com/docs/grafana/latest/alerting/set-up/provision-alerting-resources/file-provisioning/, and G-SRC-CFG).** A webhook receiver is `type: webhook` with `settings:` keys `url`, `httpMethod`, `username`, `password`, `authorization_scheme`, `authorization_credentials`, `maxAlerts`, `tlsConfig`, `hmacConfig` (`secret`, `header`, `timestampHeader`) and `headers` (G-SRC-CFG; `headers` is not in the docs example). In **file** provisioning the credentials sit under `settings` (Grafana encrypts them on import); the `secureSettings` key belongs to the HTTP provisioning API, so the setup guides emit `settings` only. The secure fields are `password`, `authorization_credentials` and `hmacConfig.secret`; extra `headers` values are stored in plain settings (not encrypted), which the guide for the `header` mode does not hide.

When `payload.template` is used the body can be anything the user templates (e.g. a hand-rolled subset). Auto-detect must
therefore not assume the default shape for explicitly custom-payload webhooks; this is user-controlled.

### 1.4 HMAC signing (supported since 12.0)

Settings (`hmacConfig`): `secret` (required), `header` (optional, default `X-Grafana-Alerting-Signature`),
`timestampHeader` (optional). Source: G-DOC "HMAC signature", G-SRC-HMAC, G-SRC-CFG.

Algorithm (G-SRC-HMAC):

```
mac = HMAC-SHA256(key = secret)
if timestampHeader != "":
    ts = decimal Unix seconds (time.Now().Unix())
    request.Header[timestampHeader] = ts
    mac.write(ts); mac.write(":")
mac.write(raw request body bytes)
request.Header[header] = lowercase hex(mac.sum())
```

- No `sha256=` prefix; the header value is bare lowercase hex.
- Signed over the raw body bytes exactly as sent. The timestamp is optional; if `timestampHeader` is empty there is no timestamp and no
  replay protection.
- There is no default name for the timestamp header (it is only sent when the user names one). Header names are user-chosen, so
  the receiver must store per-endpoint `signature_header` and `timestamp_header` config.
- The signing roundtripper is a no-op if the request has no body.
- Receiver verification: read the raw body, recompute, compare with `hmac.Equal` over the decoded or hex-encoded bytes, and when a timestamp header is configured check
  it is recent (tolerance is the receiver's choice; the docs only say "verify it's recent").

### 1.5 maxAlerts and truncation

`truncateAlerts`: when `maxAlerts > 0 && len(alerts) > maxAlerts`, keep `alerts[:maxAlerts]` and set
`truncatedAlerts = len(alerts) - maxAlerts`. Dropped alerts are simply omitted. `status`, `state`, `commonLabels`,
`commonAnnotations`, `title`, and `message` are computed from the retained alerts only. Which alerts are kept is whatever order
Grafana holds them in; do not rely on it.

### 1.6 Delivery / retry

Any non-2xx response is a failed send (G-SRC-HTTP `webhook response status`). Redelivery policy (group interval and repeat
interval handling inside Grafana's embedded Alertmanager, retry on failure): details UNVERIFIED. Respond 2xx fast.

### 1.7 Legacy alerting payload (Grafana <= 10.x)

Legacy (dashboard) alerting is no longer shipped in current Grafana (removal version not verified here); the struct below is taken from tag v10.4.0 (G-LEGACY). It is a single-alert
object, there is no `alerts[]`.

| Field | JSON type | Presence | Notes |
| --- | --- | --- | --- |
| `title` | string | always | `[<State text>] <rule name>`, e.g. `[Alerting] High CPU on web-01` (`GetNotificationTitle`) |
| `ruleId` | number | always | |
| `ruleName` | string | always | |
| `state` | string | always | `AlertStateType`: `no_data`, `paused`, `alerting`, `ok`, `pending`, `unknown` |
| `evalMatches` | array of `{value, metric, tags}` | always (may be `null` or `[]`) | `value` is a nullable float, `metric` string, `tags` map string->string |
| `orgId` | number | always | |
| `dashboardId` | number | always | |
| `panelId` | number | always | |
| `tags` | object string->string | always | Alert rule tags |
| `ruleUrl` | string | optional (`omitempty`) | Query-string shape is UNVERIFIED (fixture is an approximation) |
| `imageUrl` | string | optional (`omitempty`) | Only when the notifier is configured to include images |
| `message` | string | optional (`omitempty`) | Rule message |

Settings: `url`, `httpMethod`, `username`, `password` only (G-LEGACY `Settings.Get`). No `alerts`, `version`, `status`,
`receiver`. HTTP basic is the only built-in auth.

### 1.8 Grafana fixture-relevant caveats

- Default title/message are templates; users can override, so never parse `title`/`message` for structure.
- `status` is group-level; use per-alert `status` for rendering.
- Time values keep the sender's `time.Time` zone offset formatting (RFC 3339 with `Z` or `+hh:mm`); parse with `time.RFC3339Nano`.

---

## 2. Prometheus Alertmanager webhook receiver (payload version 4)

HTTP request: `POST` JSON (`notify.PostJSON`, `Content-Type: application/json`), `User-Agent: Alertmanager/<version>`
(`version.ComponentUserAgent("Alertmanager")`, e.g. `Alertmanager/0.35.1`; no leading `v`). AM-SRC-UTIL.

### 2.1 Top-level fields

Struct `Message` embeds `*template.Data` (AM-SRC-WH, AM-SRC-TPL). Field order as emitted:

| Field | JSON type | Presence | Notes |
| --- | --- | --- | --- |
| `receiver` | string | always | Source applies `regexp.QuoteMeta` to the receiver name before putting it in the payload, so names with regex metacharacters (for example `.`) arrive escaped (`team\.a`). Receiver name is therefore not safe as an exact key |
| `status` | string | always | `firing` if any included alert is firing, else `resolved` |
| `alerts` | array | always | See 2.2 |
| `notification_reason` | string | present in code from **v0.32.0**; documented in AM-DOC example | Values (`NotifyReason.String()`): `none`, `first notification`, `new alerts added`, `some alerts resolved`, `all alerts resolved`, `repeat interval elapsed`, `unknown`. Absent in older versions |
| `groupLabels` | object string->string | always | |
| `commonLabels` | object string->string | always | Computed over included (post-truncation) alerts |
| `commonAnnotations` | object string->string | always | Same |
| `routeLabels` | object string->string | present in code from **v0.34.0** (`json:"routeLabels"`); **not in AM-DOC example** | Labels defined on the route (`labels:` route option), rendered. `{}` when none. Treat as optional |
| `externalURL` | string | always | Backlink to the Alertmanager (`--web.external-url`) |
| `version` | string | always | Hard-coded `"4"` (string) |
| `groupKey` | string | always | `<route key>:<group labels>`, e.g. `{}:{alertname="HighCPU"}`; child routes: `{}/{severity="critical"}:{alertname="ServiceDown"}`. Built by `fmt.Sprintf("%s:%s", route.Key(), labels)` where `Route.Key()` is the matcher strings of the route chain joined with `/` |
| `truncatedAlerts` | number (uint64) | always | Alerts dropped due to `max_alerts`; `0` otherwise |

AM-DOC example lists exactly: `version, groupKey, truncatedAlerts, status, receiver, groupLabels, commonLabels, commonAnnotations,
externalURL, notification_reason, alerts[]`. The prompt's field list matches, minus `notification_reason` and `routeLabels`.

Custom payload (AM-DOC, `payload` option, AM-SRC-WH `renderPayload`): since v0.32.0 the whole body can be replaced by user-defined
JSON. Detection of such webhooks by shape is impossible.

### 2.2 Per-alert fields

Struct `template.Alert` (AM-SRC-TPL). No other fields.

| Field | JSON type | Notes |
| --- | --- | --- |
| `status` | string | `firing` / `resolved` |
| `labels` | object string->string | |
| `annotations` | object string->string | |
| `startsAt` | string RFC 3339 | |
| `endsAt` | string RFC 3339 | `alert.Alerts()` sets `EndsAt = time.Time{}` for every alert that is not resolved yet (AM-SRC-ALERT), so **every firing alert has `endsAt: "0001-01-01T00:00:00Z"`**, even though the Prometheus `endsAt` is a future timestamp. Only resolved alerts carry a real `endsAt` |
| `generatorURL` | string | Prometheus graph link (empty if the sender omitted it) |
| `fingerprint` | string | 16 hex chars |

Not present: `silenceURL`, `dashboardURL`, `panelURL`, `values`, `valueString`, `orgId`, `imageURL`.

### 2.3 Receiver configuration (`<webhook_config>`, AM-DOC, `notify/webhook/config.go`)

| Option | Default | Notes |
| --- | --- | --- |
| `send_resolved` | `true` | Resolved alerts are notified when true. When false, no resolved notification is ever sent, so a receiver never sees `status: resolved` |
| `url` / `url_file` | | Mutually exclusive. `url` is a secret and is templated |
| `http_config` | global | See 2.4 |
| `max_alerts` | `0` | Truncates to the first N alerts; `truncatedAlerts` reports the rest. `0` = unlimited |
| `timeout` | `0s` | No effect if higher than `group_interval` |
| `payload` | none | Custom JSON body (v0.32.0+) |

Retry: 2xx = success; 5xx (and transport errors) = Alertmanager retries; any other non-2xx (e.g. 4xx incl. 401/404/429)
is **unrecoverable** and the notification is dropped for that flush (AM-SRC-UTIL `Retrier.Check`, no extra retry codes for
webhook). So returning 4xx for a bad secret loses the alert; use 5xx only for transient errors.

### 2.4 `http_config` authentication (AM-DOC)

- `basic_auth` (`username`, `password` or `password_file`) and `authorization` (`type` default `Bearer`, `credentials` or
  `credentials_file`) are mutually exclusive; `oauth2` cannot be combined with either.
- **Custom headers ARE supported natively** through `http_config.http_headers` (header name -> `values` / `secrets` / `files`).
  This contradicts the assumption in the project brief. "Headers that are set by Prometheus itself can't be overwritten." Which
  Alertmanager version introduced `http_headers` is UNVERIFIED (it comes from `prometheus/common` http_config).
- `tls_config`, `proxy_url`, `follow_redirects`, `enable_http2` also exist.
- **No HMAC / payload signing** anywhere in `webhook_config` or `http_config` (verified by absence in the docs and in
  `WebhookConfig`). The only authenticity options are basic auth, bearer/authorization, OAuth2, custom static headers, mTLS.

### 2.5 Grouping, repeat and truncation behaviour

- `group_by`, `group_wait` (30s), `group_interval` (5m), `repeat_interval` (4h) per route (AM-DOC). A notification is sent for
  a group on `group_wait` first, then at each `group_interval` if new alerts fired or resolved; otherwise when `repeat_interval` has elapsed
  (rounded up to a multiple of `group_interval`). Repeat notifications re-send the full current group with the same `groupKey`
  and, in v0.32+, `notification_reason: "repeat interval elapsed"`.
- Payloads re-send alerts that were already delivered earlier (same `fingerprint`, same `startsAt`), so the receiver's idempotency key
  should include the status and `endsAt` as the brief suggests; `groupKey` is stable across repeats.
- Truncation: only the first `max_alerts` alerts of the group are sent; `status` and `commonLabels` are computed on the sent subset.
- A resolved alert is included in exactly the flush after it resolves (when `send_resolved` is true) and then removed from the group.
  Exact retention semantics beyond that UNVERIFIED.

---

## 3. Auto-detect heuristics (recommended)

Explicit `source` always wins. For `auto`, score in this order.

**Grafana (Unified Alerting) signals**

1. Strong: top-level `orgId` is a number AND `state` in {`alerting`, `ok`} AND (`title` or `message` present).
2. Strong: any alert has `silenceURL`, `dashboardURL`, `panelURL`, `valueString`, `values`, `ruleUID` or `imageURL` keys (Alertmanager never has them).
3. Medium: `version == "1"`.
4. Hint: `User-Agent` exactly `Grafana` (not user-overridable in Grafana); header `X-Grafana-Alerting-Signature` (default HMAC header, user-renamable).
5. Legacy Grafana: no `alerts` array and top-level `ruleId` AND (`evalMatches` or `ruleName`). Parse via the legacy parser, set source `grafana` with a `legacy` flag.

**Alertmanager signals**

1. Strong: `version == "4"` AND `alerts` array AND none of the Grafana-only keys above.
2. Strong: top-level `notification_reason` or `routeLabels` (Alertmanager only).
3. Hint: `User-Agent` has prefix `Alertmanager/`.

**Pitfalls**

- Grafana can also forward alerts to an external Alertmanager. Those arrive in Alertmanager v4 format (with Grafana-style labels such as
  `grafana_folder`); decide by shape, never by labels.
- Both formats carry `status`, `receiver`, `alerts[]`, `groupLabels`, `commonLabels`, `commonAnnotations`, `externalURL`,
  `groupKey`, `truncatedAlerts`, so those do not discriminate.
- Custom payloads (`payload` in either source) may match nothing; fall back to the Alertmanager-compatible parser and log it as brief says.
- A proxy can rewrite `User-Agent`; treat it as a tie-breaker, not a primary signal.
- Version fields are strings: `"1"` (Grafana) vs `"4"` (Alertmanager).

## 4. Auth options the ingest endpoint should accept

| Capability | Grafana | Alertmanager |
| --- | --- | --- |
| Basic auth | yes (`username`/`password`) | yes (`http_config.basic_auth`) |
| Bearer / Authorization | yes (`authorization_scheme` + `authorization_credentials`) | yes (`http_config.authorization`) |
| Custom static header | yes (`headers`, restricted list, v12.0+) | yes (`http_config.http_headers`) |
| HMAC signature | yes, SHA-256 hex, optional timestamp (v12.0+) | **no** |
| OAuth2 client credentials | yes | yes |
| Secret in URL | possible (templated `url`, plain text, discouraged) | possible (`url` is a secret) |

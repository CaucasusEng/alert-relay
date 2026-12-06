# testdata

Webhook payload fixtures for the Grafana and Alertmanager source parsers. All hostnames use `*.example.com`, all
identifiers and fingerprints are fake, all timestamps are consistent (base time `2026-12-04T09:00:00Z`).

Verified schemas and source URLs: `docs/webhook/PAYLOADS.md`. Fixtures are the request **body** only; headers (User-Agent,
HMAC) are listed in PAYLOADS.md and should be supplied by tests.

Model for the Grafana fixtures: the `webhookMessage` struct in `grafana/alerting` `receivers/webhook/v1/webhook.go` plus
`ExtendedAlert` in `templates/template_data.go`, cross-checked with the expected JSON in `webhook_test.go` and with the
Grafana webhook docs (v13.3 "latest"). Titles and messages are rendered with the real default templates in
`templates/default_template.go`.

Model for the Alertmanager fixtures: `Message` in `notify/webhook/webhook.go` (v0.35.1) plus `template.Data` / `template.Alert`
in `template/template.go`, and the payload in the `<webhook_config>` section of the Prometheus docs.

## Headers per source

Fixtures are bodies only. A test or the preview endpoint adds the headers a real sender would send (PAYLOADS.md 1 and 2;
the Alertmanager sample fixtures embedded in `internal/source/alertmanager` carry exactly these).

| Source | Header | Value | Notes |
| --- | --- | --- | --- |
| alertmanager | `Content-Type` | `application/json` | |
| alertmanager | `User-Agent` | `Alertmanager/0.35.1` | `Alertmanager/<version>`, no leading `v`. A detection hint only. |
| grafana | `Content-Type` | `application/json` | |
| grafana | `User-Agent` | `Grafana` | Not overridable in Grafana. A detection hint only. Not claimed for `legacy.json` (the legacy notifier's User-Agent is UNVERIFIED). |
| grafana | `X-Grafana-Alerting-Signature` | lowercase hex HMAC-SHA256 | Only when HMAC signing is configured; the header name is user-chosen (this is the default). |

## Sample copies

`internal/source/<source>/samples/` holds curated byte-for-byte copies of files in this directory (go:embed cannot reach the
repository root). Refresh them with `make sync-samples`; add a new one with
`make sync-samples SAMPLES="alertmanager/v4_firing.json"`. A test in each source package fails when a copy drifts.

## grafana/

| File | What it covers |
| --- | --- |
| `firing.json` | One firing alert, `values` populated, `dashboardURL`/`panelURL` empty, `ruleUID` and per-alert `orgId` present, `endsAt` zero value. |
| `resolved.json` | Same alert resolved: real `endsAt`, `status: resolved`, `state: ok`. |
| `grouped.json` | Grouped by `alertname`: 3 alerts, 2 firing + 1 resolved. Group `status: firing`, title `[FIRING:2, RESOLVED:1]`. |
| `multi_alert.json` | Grouped by `grafana_folder`: 3 different rules firing. `commonLabels` contains only the folder. Title ends with a trailing space (exactly what the default template produces when common labels equal group labels). |
| `truncated.json` | `maxAlerts = 2` with 5 alerts: 2 included, `truncatedAlerts: 3`. |
| `full.json` | `dashboardURL`, `panelURL`, `silenceURL`, `values`, `valueString` all populated. |
| `minimal.json` | Lenient-parsing case: `values: null`, `valueString: ""`, empty `generatorURL`/`dashboardURL`/`panelURL`, no `ruleUID`, no per-alert `orgId`, empty `groupLabels`. Shape mirrors the first case in `webhook_test.go`. |
| `legacy.json` | Legacy dashboard-alerting webhook (single object, no `alerts[]`): `ruleId`, `ruleName`, `state`, `evalMatches`, `tags`, `ruleUrl`, `imageUrl`, `message`, `title`, `orgId`, `dashboardId`, `panelId`. Modelled on `WebhookNotifierBody` at Grafana tag v10.4.0. |

## alertmanager/

| File | What it covers |
| --- | --- |
| `v4_firing.json` | One firing alert. Current (v0.34+) shape: includes `notification_reason` and `routeLabels`. `endsAt` is the zero value. |
| `v4_resolved.json` | Resolved alert with real `endsAt`, `notification_reason: all alerts resolved`. |
| `v4_zero_endsat.json` | Two firing alerts, both with `endsAt: 0001-01-01T00:00:00Z`. Written in the pre-v0.32 shape (no `notification_reason`, no `routeLabels`) so it doubles as a backward-compatibility fixture. Child-route `groupKey`. |
| `grouped.json` | Grouped by `alertname`: 2 firing + 1 resolved, `notification_reason: some alerts resolved`. |
| `truncated.json` | `max_alerts: 2` with 5 alerts: 2 included, `truncatedAlerts: 3`. |

Note: in Alertmanager every firing alert is exposed with the zero `endsAt` (`alert.Alerts()` zeroes it for unresolved
alerts), so the zero value appears in all firing fixtures, not only `v4_zero_endsat.json`.

## UNVERIFIED items in fixtures

These values are plausible but were not confirmed from docs or source; parsers must not depend on them.

- Grafana `groupKey` text. Fixtures use `{}:{alertname="X"}` (Alertmanager style). Grafana's auto-generated route key text is
  UNVERIFIED. `minimal.json` uses `{alertname="TestAlert", instance="example.local:9100"}` as a stand-in.
- Grafana `generatorURL` path (`/alerting/grafana/<ruleUID>/view?orgId=1`). The docs say only "URL of the alert rule in the Grafana UI".
- Grafana `valueString` exact text (`[ var='B' labels={...} value=... ]`). The field exists in code but is not in the docs.
- Grafana per-alert `orgId`, `ruleUID`: present in code and in the library test, not in the docs table.
- Grafana `appVersion`, `embeddedImage`, `enrichments`, `imageURL`: not included in any fixture (optional, `omitempty`).
- Legacy `ruleUrl` query string (`tab=alert&viewPanel=2&orgId=1`) and `imageUrl` path are approximations; only the field names and types are verified.
- Alertmanager `routeLabels` is in the v0.34+ source but missing from the docs example; fixtures include it as `{}`.
- Receiver names in the fixtures (`webhook-ops`, `team-ops-webhook`) contain no regex metacharacters, so Alertmanager's
  `regexp.QuoteMeta` escaping of the receiver name does not show up here.

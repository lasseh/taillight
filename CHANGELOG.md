# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/).

Releases are tagged `vX.Y.Z` ([semver](https://semver.org/)). The
**[Unreleased]** section accumulates changes as they land on `main`; cutting a
release moves its entries under a new `## [vX.Y.Z] - YYYY-MM-DD` heading.
`make release` drives the process — see [CONTRIBUTING.md](CONTRIBUTING.md).

## [Unreleased]

<!-- Add entries here under Added/Changed/Fixed/Security. When cutting a
     release, move them under a new "## [vX.Y.Z] - YYYY-MM-DD" heading. -->

## [v0.2.0] - 2026-12-24

**Migrations:** this is the first tagged release, and its schema is at migration
000032. A new install runs 000001 to 000032; a deployment that followed `main`
runs the ones above its current number. Two of them change settings or data
that you may want to note first: 000012 resets the silence and coalesce times of
every notification rule to the defaults, and 000022 deletes analysis schedules
and reports for the removed `all` feed. Entries marked **Upgrade** below name
the steps that other changes need.

A database created before 2026-03-27, which includes 0.1.0, can't be upgraded:
the migrations were renumbered that day. Start with an empty database.

> The terminal UI (`taillight-tui`) and the SSH server that hosts it
> (`taillight-wish`) were extracted into a separate repository —
> https://github.com/lasseh/taillight-tui. Their changelog now lives there.

### Added

- Feeds page (`/feeds`, header link or `5`) with netlog, srvlog and applog stacked and live, for a vertical monitor. Each feed can be removed from the page, which the browser remembers, and "reset layout" brings them all back
- Feeds: filters set by a link, such as one severity from a dashboard card, show as a chip in the filter bar and can be removed there
- Go shipper library: `Config.BlockWhenFull` makes a log call wait for room in the buffer instead of dropping the entry

#### OpenTelemetry log export
- `taillight serve` exports its own logs over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT`) is set, alongside the console and the optional self log shipper. Each record carries `service.name` (`taillight`, or `OTEL_SERVICE_NAME`), `service.version` and the source file, line and function of the call that logged it; `otlp_min_level` / `OTLP_MIN_LEVEL` (default `info`) sets the lowest level exported, independent of `LOG_LEVEL` and the log shipper, and `OTEL_RESOURCE_ATTRIBUTES` adds resource attributes. Off when no endpoint is set or `OTEL_SDK_DISABLED=true`; buffered records are flushed on shutdown. Export errors go to the console at most once a minute, with a count of the ones held back, instead of one raw stderr line per failed batch
- `docker-compose.yml` passes `TAILLIGHT_VERSION` to the API image build as `VERSION` (default `dev`, as before), and the `OTEL_*` variables above and `OTLP_MIN_LEVEL` to the `api` service

#### Mute rules
- Time-boxed mute rules for the netlog and srvlog feeds: a rule matches hostname (exact or `*` wildcard), program and/or message text the same way the feed filter does, carries a required reason and its creator, and expires after 24h by default, capped at 7 days. `GET /api/v1/mute-rules` (read scope) lists active rules plus those ended in the last 7 days; `POST`, `PATCH /{id}` (expire in a new duration, also revives an ended rule) and `DELETE /{id}` (unmute) need admin scope. Stored in the new `mute_rules` table (migration 000024); writes take effect immediately, and the in-memory set also reloads every 30s
- Netlog and srvlog events matching an active rule carry `muted_by` (the rule id) on live SSE events, SSE backfill, list, detail and device responses; unmuted events are unchanged. Muted events are still stored, but skip notification engine rules (Slack, webhook, ntfy, email) and browser push. Scheduled summary digests and AI analysis still include them
- `hide_muted=true` on `GET /api/v1/netlog` and `GET /api/v1/srvlog` excludes rows matching active rules from history, keeping pages full; an invalid value is a 400
- Show/hide-muted button next to clear in the netlog and srvlog bottom bar, hiding by default and remembered per browser and feed. While hiding, history loads send `hide_muted` and a badge counts live muted events hidden since load; muted rows that are shown render dimmed
- Mutes tab on the Notifications page (`?tab=mutes`, visible to read-only users) lists the rules; admins can add a mute, expire it in 1h/4h/24h/7d, or unmute. The inline event detail gets an admin-only "mute similar" link that opens the create form prefilled from the event, and a "muted · rule #N" line on muted events
- `taillight_muted_events_total{feed}` counts ingested events marked muted at dispatch

#### Auth
- OIDC single sign-on (`oidc.` config block, default off): Authorization Code + PKCE against any OpenID Connect provider, with endpoint discovery, ID-token validation, allowed-domain/user/group gating, and admin-group mapping. Users provision on first login keyed on the `(issuer, subject)` claims — never linked to existing local/LDAP accounts — carry no local password, and get an ordinary `tl_session` session; API-key auth is untouched. The login page shows a "Sign in with SSO" button when the `oidc` feature flag is on

#### Analysis
- Analysis can run on an OpenAI-compatible server (LiteLLM, vLLM) with an API key: `analysis.api: openai` sends reports to `{analysis.api_url}/v1/chat/completions` with `Authorization: Bearer <analysis.api_key>` (also read from `ANALYSIS_API_KEY`), and `analysis.ca_file` trusts an internal CA on top of the system roots. Ollama stays the default and its requests are unchanged. `num_ctx` is not sent on this API; a prompt the server refuses as over its context, or a reply ending in `finish_reason: "length"`, fails the run as on Ollama, a reply with no content fails it instead of storing an empty report, and a 401 fails it with an error naming `analysis.api_key`. Startup stops on an unknown `analysis.api`, or on `openai` without `api_url` or `api_key`
- Applog is a third analysis feed: a daily brief for the developers who own a service. Its own gather ranks services by new templates, then error-rate change, then warning-rate change; raw-row queries read WARN and above only, while volume and silent-service detection use the hourly aggregate. Reports take a `services` scope (`GET /api/v1/analysis/services` feeds the picker), the daily and incident prompts, and caps under `analysis.applog` sized for a 32k context (ADR 0006)
- `loadgen-applog --scenario analysis` writes a repeatable 300-service, 8-day data set with planted signals straight to the database, and `make test-integration` runs the applog analyzer over it against a fake Ollama (set `APPLOG_PROMPT_OUT` to keep the prompts for tuning)
- Email completed analysis reports by selecting email notification channels on a schedule (`notify_channel_ids`); channel ids are validated as existing email-type channels and snapshotted onto each report at enqueue time

#### Netlog feed
- Add netlog feed backend: model, store, broker, handlers, LISTEN/NOTIFY
- Add netlog frontend feed with rsyslog dual-port config
- Add loadgen-netlog CLI command, analysis multi-feed support, OpenAPI spec
- Parameterize analysis engine by feed (srvlog, netlog, all)
- Add netlog notification rules, unify syslog summary types
- Unify syslog sections with fuchsia netlog color
- Add "view all logs" link on netlog device detail page

#### Hosts page
- Add hosts overview endpoint with per-host stats
- Add hosts page with status cards, expandable rows, and filters
- Add status dots, sparklines, and error ratio to hosts table
- Show host IP address on device detail pages

#### Device pages
- Redesign device page with fullscreen layout and SyslogRow-based logs
- Redesign applog device page to match syslog device layout
- Show emerg/alert/crit/error severity cards matching dashboard layout
- Update device stats in real-time from SSE instead of polling
- Persist active log tab in URL query across refreshes
- Add responsive mobile layout for top messages
- Pre-compute msg_pattern on INSERT for fast top-messages queries
- Show 7d timespan label on device top messages heading

#### Notifications
- Add ntfy notification backend for mobile push alerts
- Add ntfy channel type to notification UI
- Add email channel type to notification channels UI
- Add scheduled summary digests for log activity
- Add per-user browser notification preferences

#### Authentication
- Add LDAP authentication for FreeIPA integration
- Add user management admin page

#### Home dashboard
- Add severity timeline stacked bar charts
- Add edit dashboard to hide/show home page widgets
- Make severity/level counts clickable links to filtered views
- Auto-reconnect home dashboard when API recovers
- Add global connection loss banner to all pages

#### Mobile
- Make syslog and applog pages mobile-friendly
- Add apply button to mobile filter panels
- Use two-line log rows on mobile for better readability
- Redesign mobile log rows with severity color bar
- Use color bar layout for home page log rows

#### Filtering
- Add wildcard glob support to host dropdown search
- Support exact severity filter via `?severity=` query param
- Add exact level filter (`level_exact`) for applog events
- Make detail fields clickable to apply as filters
- Add focus mode to hide header and filters on log views

#### Analysis reports
- Scope analysis reports to specific hosts: `GET /api/v1/analysis/hosts` endpoint, host picker in the create-report panel, host scope surfaced in the report list and detail
- Make analysis prompts scope-aware so host-scoped runs focus on the selected hosts
- Email delivery of completed analysis reports: the email backend renders the report markdown inline in the message body (goldmark), fired via a worker hook with CAS idempotency, recipients set by `analysis.notify_emails`; dormant `attach_pdf` plumbing committed but off by default
- Print-friendly analysis report export: "Export PDF" prints a server-rendered standalone document (`GET /api/v1/analysis/reports/{slug}/print`) via a hidden iframe, so the full report paginates across multiple A4 pages instead of clipping to one. Mail and print share one renderer (`internal/report`) — a paper-light masthead for print, the dark-bar card for email — so the two formats never drift
- Short-circuit empty-window analysis runs without calling the LLM
- Show report created date/time as an inline pill, human-readable titles in the report list, and an ops-briefing header on report detail
- Gate the "Analysis Reports" nav link on an `analysis` feature flag (served from `GET /api/v1/config/features`, sourced from `analysis.enabled`) so the link is hidden on deployments without analysis

#### Log feeds
- Sliding-window scrollback keeps web log feeds bounded in memory while paging back through history

#### Export
- Add CSV export for filtered log results

#### Rsyslog
- Extract Arista/Cisco event tags into msgid and strip from message
- Add state, Arista/Cisco interface, and MAC highlighting
- Add severity rewrite filter to downgrade ESWD_DAI_FAILED to notice
- Add output_dropped ruleset for logging filtered messages

#### Infrastructure
- Add demo_mode config to block write endpoints
- Self-host JetBrains Mono for offline/air-gapped deployments
- Add gzip, static asset caching, and SPA headers to nginx configs
- Add continuous aggregates for syslog and applog summaries
- Add database hardening migration
- Harden server configuration
- Add frontend unit tests and global error boundary
- Add taillight-handler Python package for PyPI
- Configure Dependabot for all package ecosystems

#### UX polish
- Add arrow indicator to hostname links in log detail
- Add severity level label to applog detail header
- Default API key scope to ingest, improve selection visibility
- Add subtle pulse animation to paused banner
- Add severity level details to empty state messages

#### Observability & operations
- Per-operation database query metrics (`taillight_db_query_duration_seconds`, `taillight_db_query_errors_total`) via a pgx `QueryTracer`
- Per-channel circuit-breaker state gauge (`taillight_notification_breaker_state`) and transition counter, so operators can alert on a channel's breaker opening
- Server-wide HTTP `ReadTimeout` to bound slow-drip request bodies; panic-induced 500s are now recorded in request metrics
- Standalone `idx_applog_id` index backing SSE Last-Event-ID backfill and single-event lookups, built per-chunk to avoid blocking ingest
- Gated database integration test harness (`make test-integration`, ephemeral TimescaleDB) plus a CI job, covering keyset pagination, batch-insert ordering, and the API-key/user join
- Tagged releases: `make release` tags `vX.Y.Z` and CI builds the cross-platform `taillight`/`taillight-shipper` binaries, the GitHub release, and the Docker image — see CONTRIBUTING.md (reverses the earlier no-releases convention; ADR-0005)
- Golden-fixture contract tests locking the three event shapes, the list/detail envelopes, and the applog ingest request across the Go API and the frontend (ADR-0004); OpenAPI spec backfilled to the full route set with per-operation auth-scope markers, plus a route-inventory test that fails CI when a route lacks a spec entry
- Listener→broker delivery integration test in the DB harness; table-driven scheduler tests (isDue/period/DST); frontend suites for highlighter XSS regression, SSE reconnect/backoff, API response handling, and filter↔URL round-trips — the frontend vitest suite now runs in CI and `make test`
- ADRs 0002–0005 recording the 2026-07 architecture-review decisions

### Changed

- Python SDK: needs Python 3.10 or newer. Python 3.9 no longer gets security fixes, and GitHub's current runners don't have it
- Escape closes every dialog, as it did for analysis schedules only
- The sign-in card no longer shows the "Sign in to your account" line under `[Taillight]`
- Production deploys release tags instead of `main` (ADR-0007). `make release` now runs only on a clean `main` that matches `origin/main`, runs `make lint` as well as `make test`, and refuses a version that `frontend/package.json` and the OpenAPI `info.version` don't carry. The release workflow runs the full CI on the tagged commit before it builds anything. Local builds take their version from the last `v*` tag only, so they no longer report the Python SDK's `py-v0.1.0`, and `taillight-shipper --version` prints the build version
- Home dashboard: asks the database for much less. Heatmaps refresh every 5 minutes instead of every 30 seconds, and three queries whose results were never shown are gone
- App log search matches parts of words in the message and the attrs, everywhere. History matched whole words while the live feed matched parts of words in the message only, so a hit could vanish on reload. A service or host name is no longer found by the search; use their filters. Migration 000031 drops the unused search index
- **Upgrade note:** a number or duration in the config that does not parse now stops startup with an error naming the key. `netlog_days: 180d`, `0` or an empty value used to load as 1 day, which startup then applied as the delete policy, and `send_timeout: 10` meant 10 nanoseconds. Durations need a unit (`10s`), and retention is a whole number of days, 1 or more
- When a feed has more than 10000 distinct hosts, programs, tags, services or components, the filter dropdowns and the analysis pickers list the 10000 most recently seen ones instead of the first 10000 in the alphabet. Migration 000030 adds the indexes
- The meta list endpoints (hosts, programs, tags, services, components) and `GET /api/v1/analysis/hosts` and `/analysis/services` take a `search` parameter: a case-insensitive substring match over every cached value, exact match first, under the same 10000-value cap. The analysis host and service lists are now capped at 10000 too. Values with no event inside their feed's retention drop out of all these lists: the meta cache triggers record when each value last logged, at most once an hour (migration 000028), and the api prunes the caches hourly. Values cached before the upgrade count as seen at the migration, so they drop out one retention period later unless they log again
- The host, program, service and component filter dropdowns and the analysis report picker look typed text up with that `search` parameter, so a value past the cap of the loaded list can still be picked; the program, service and component dropdowns gain a search box. A `*` pattern still matches the loaded list and can be picked as typed
- Log messages and raw messages longer than 512 characters, and applog attrs JSON longer than 2048, now render as plain text without syntax colouring, so highlighting one message cannot hold up the page. Hostname wildcard filters in the feeds match with a linear scan instead of a regex, with the same results
- Hostnames containing `*`: the inline event detail no longer offers "mute similar" for such an event, because a mute rule would read the `*` as a wildcard, and the bundled rsyslog rulesets now drop these events instead of storing them. The netlog ruleset drops them after `output_critical`, so crit/alert/emerg lines still reach the critical log
- Notifications: a 400, 413 or 422 answer from Slack, a webhook or ntfy now fails only that notification. It is logged as `failed` once, is not retried, and no longer counts toward the channel's circuit breaker, so other alerts on the channel keep flowing; 401, 403, 404, 408, 429 and 5xx still count as channel failures. Control characters are removed from ntfy titles, where they used to fail the send, and from email headers, Slack code-block text is cut after escaping so the whole section fits Slack's 3000-character limit, and message cuts in Slack, ntfy and email no longer split a multibyte character
- Srvlog and netlog notification digests now keep a trimmed copy of the last event, as applog digests already did: the message is capped at 4096 bytes and `raw_message` and `structured_data` are dropped. This changes three things. The default webhook body for a syslog digest carries at most 4096 bytes of `message`. A custom webhook template sees nil for `RawMessage` and `StructuredData` on `.SrvlogEvent` and `.NetlogEvent` in digests. Digest rows in `notification_log` (returned by `GET /api/v1/notifications/log`) store the capped message without `raw_message` or `structured_data`. The first alert for a fingerprint and its log row still carry the full event
- **Upgrade:** docker compose now passes `REAL_IP_HEADER` and `TRUSTED_PROXIES` from `.env` to the API. If your `.env` sets `REAL_IP_HEADER`, also set `TRUSTED_PROXIES` (or `trusted_proxies` in `api/config.yml`) to the reverse proxy's addresses, such as the compose network's subnet, or the API stops at startup. A `real_ip_header` set only in `api/config.yml` loads as before
- The API image is built with `-trimpath`, so source paths in logs and stack traces read `github.com/lasseh/taillight/...` (the `api/` directory) instead of `/src/api/...`
- With `ldap.enabled`, startup now fails when `ldap.url` is empty or `ldap.user_filter` does not contain exactly one `%s`, instead of every LDAP login failing at runtime
- Applog ingest accepts more level aliases (syslog-style `EMERG`/`ALERT`/`CRIT`/`ERR`/`NOTICE`, Java `SEVERE`, single-letter glog prefixes), all normalised to the five canonical levels at ingest; the applog summary rollups now classify levels through the same normaliser instead of ad hoc string matches
- Restructured the daily analysis brief from five sections (TL;DR / Top Incidents / Anomalies / Correlations / Action Queue) to a lean one-screen read: TL;DR / Needs Action (≤3 two-line items, merging incidents with their actions) / What Happened (≤6 one-line bullets, change events first, clusters collapsed to single lines — no more correlations table or `<details>` HTML, which the email/print renderer dropped anyway) / Watch (≤3 bullets), closed by an italic baseline footer. The validator now also rejects daily replies over 70 non-blank lines (triggering the existing corrective retry), and a new `analysis_completion_tokens` histogram tracks length drift. Default `analysis.model` is now `gpt-oss:20b` (what the prompts are tuned against) and `analysis.num_ctx` 32768 — the old 8192 default silently truncated real 15-17k-token prompts
- Store files realigned to consumer-interface clusters — one `Store` type, ~13 domain files, zero signature changes (ADR-0003); identical srvlog/netlog summary queries folded into a shared helper
- Merged the srvlog/netlog presentational clones (filter bar, row, detail, table) into shared components with thin per-feed bindings; VolumeView feed tabs render through one `VolumeChartPanel`; AppHeader menus are data-driven from a single `navItems` source
- Ingest clients enforce the server contract client-side: `pkg/logshipper` and the Python SDK fail loud on a missing service and truncate oversized messages instead of silently losing whole batches
- Frontend blocking gate grew from type-check-only to type-check + ESLint (errors-only) + Prettier check, after a mechanical bulk-format of the codebase
- Analysis feed `all` (the srvlog+netlog union) is removed; a run targets exactly one feed. Migration 22 deletes any `all` schedules and reports (ADR 0006)
- SSE search filtering is allocation-free on the broadcast hot path

- LDAP auth: replace the single `admin_group` DN with a `group_role_map` (group full-DN or bare CN → `admin`/regular role; matched case-insensitively, highest role wins, membership in no mapped group denies login), add an optional `ca_bundle` to trust an internal CA without `tls_skip_verify`, and drop the FreeIPA-only `nsAccountLock` account-lock check now that AD is supported
- Overhaul the analyzer data block sent to Ollama: srvlog rows now group by `COALESCE(NULLIF(msgid,''), msg_pattern)` so RFC 3164 events (sshd/systemd/kernel/cron) reach the prompt instead of being dropped; each top signature ships with 1-2 verbatim sample messages, a 12-48 cell volume sparkline with peak timestamps, top programs/facilities for srvlog, and per-signature host distribution; system prompts updated across daily/weekly/incident with anti-hallucination rules around quoting samples
- Rework `/analysis`: async per-feed reports with `pending`/`running`/`completed`/`failed` lifecycle, slug-based URLs (`/analysis/reports/<feed>-YYYY-MM-DD-HHMM`), single-worker queue (depth 5) with partial-unique-index guard against duplicate active runs, in-DB recurring schedules (`analysis_schedules`) replacing the single `analysis.schedule_at`/`analysis.feed` config keys
- Rename syslog to srvlog across entire codebase
- Rename dashboard to volume, move alerts to settings dropdown
- Flatten dropdown menu into page links and account sections
- Consolidate 14 migrations into 8 clean files
- Extract generic broker with type-safe fan-out
- Move logshipper to standalone module at `pkg/logshipper/`
- Replace `nxadm/tail` with custom tailer to ensure follow-only mode
- Simplify log detail views: remove redundant tags, event IDs, raw message
- Merge attributes into message box on applog detail page
- Change "paused" label to "auto-scroll off" in status bar
- Change license from GPL-3.0 to MIT
- Improve light themes with white-card-on-gray-canvas pattern
- Bump color contrast ratios to pass WCAG AA across all themes
- Improve Lighthouse scores across all categories
- Unify srvlog/netlog/applog SSE handlers into one generic streamer behind a testable sink seam
- Extract shared filter query-param parsing/validation across srvlog/netlog/applog
- Unify the notification engine's per-plane rule fan-in into one generic handler
- Enforce the notification Rule kind↔fields invariant via `Rule.Validate`, closing an UpdateRule validation gap
- Share the syslog filter→SQL builder and meta-string queries between srvlog and netlog stores
- Make rate-limiter and circuit-breaker eviction testable via an internal seam
- Extract the LISTEN/NOTIFY dispatch into a testable `ingestbridge` module
- Calibrate the analyzer's hardware/CPU urgency: ban threshold/catastrophe vocab, make the hardware-escalation rule three-clause-mandatory, auto-escalate hardware faults, group new-signature families, and render CPU/correlation data as badges and tables
- Sharpen the daily prompt for senior Juniper/network engineers; require a status line in the TL;DR; pin report sections and retry on structural drift; cap clusters, truncate signatures, and force host backticks
- Make analyzer timeouts configurable and raise defaults (`ollama_timeout` 2h, `run_timeout` 4h)
- Strip oversized applog attrs from list and SSE responses to keep payloads bounded

### Removed

- **Feed feature flags** (`features.srvlog`, `features.netlog`, `features.applog`) — all three log feeds are now always enabled. The flags had three different meanings (only netlog was fully gated) and no known deployment disabled a feed. `GET /api/v1/config/features` keeps its response shape: the feed keys now always report `true`, and `analysis` remains the one real flag. Deployed configs with a `features:` block are unaffected — unknown keys are ignored
- Dormant `attach_pdf` email plumbing (channel config flag, `PDFRenderer` interface, multipart/mixed attachment path) — removed before ever being wired to a renderer; an `attach_pdf` key in existing channel configs is now silently ignored. Design preserved in git history

### Fixed

- Docker: the API and frontend images take Alpine's published security updates when they are built. The base images lag them, and the release scan refused the API image
- Feeds: the browser's Back button returns to the place you had scrolled to, where it used to jump to the oldest loaded event
- The status badge on a feed shows the state of that feed's stream, not of any stream. The dashboard offers to reset its layout when every widget is hidden, which it never did
- Notification, mute and analysis schedule forms no longer close when a text selection ends outside them, and a tall channel form can be scrolled
- rsyslog: the file with critical netlog messages is rotated at 10 MB. It grew without limit
- Docker Compose passes the secrets set in `.env` on to the API. The example config no longer ships the API's own logs, which were refused without an API key
- Digests: messages that differ only in a number or an address count as one top issue. Saving a digest schedule returns its time as it was given
- A request stopped by the 30 second timeout is logged, and `serve` exits with an error when it cannot listen on its port
- Password resets and deactivations report an error when the user's sessions could not be ended, and revoking an API key no longer answers "not found" when the database fails
- Login while the LDAP directory is down says so, instead of "invalid username or password". Local accounts still log in
- Python SDK: `logger.exception()` now sends the traceback, as the `exception` attr. A failed batch is sent once more instead of being dropped, and what is left at exit goes out in requests the server accepts. Entries the server would refuse are made to fit, since one of them took its whole batch with it. An `endpoint` that is not a URL raises `ValueError` instead of losing every log in silence, redirects are not followed, and `send_failed` counts entries, not batches
- Analysis pages: a failed first load no longer stays on screen after later ones succeed, and a deleted report is not requested again every 3 seconds
- Feeds: Escape and focus mode act only on the feed on screen, where they used to throw away the scrolled-back history of the others, and Escape in a dropdown or search field no longer jumps to live
- Browser tabs left open: when the login has run out, a live feed goes to the login page instead of saying "Cannot connect to server" forever. After an upgrade, opening a page the tab had not loaded yet reloads it instead of doing nothing. The login page keeps retrying while the server is away
- Notification forms: saving a rule or ntfy channel keeps `group_by` and `priority`, which only the API can set. An analysis schedule can be saved again after one of its channels was deleted (migration 000032 clears the ones already stuck). The notification log can be filtered on suppressed entries and says when it shows only the newest 500
- Device pages: the first page of history is no longer counted twice in the totals, new errors show up in the critical list at once, and events that arrive while history loads are kept
- Volume page: every tab refreshes while it is open, and a slow reply for another range is no longer drawn. The rsyslog queue chart no longer grows with the bucket size, the rsyslog tab says "no data since" when statistics stop instead of "all ok", and the taillight tab includes netlog in its event rate, chart and drop warnings
- Home dashboard: the combined syslog trend no longer shows "NaN%" when a feed went silent, recent event lists refill after a break in the stream and say when they could not be loaded, and live events come back after an outage even if one feed keeps failing
- Device pages: the top messages load much faster with long history, and an unknown host no longer has the address "invalid IP"
- Docker Compose: logs that rsyslog has queued while the database is away now survive recreating its container (new volume `rsyslog-spool`)
- CSV export: a file cut at 100,000 rows ends with a row that says so, and a database error fails the download. Both used to give a normal-looking but incomplete file
- Taillight's own metric charts count all growth between snapshots. The 1 h charts showed half the real rate, and a restart showed up as millions of events
- Alerts for app logs name both the service and the host in Slack, email and ntfy. Slack and email left out the service, ntfy digests the host
- Live feeds: scrolling up after returning to live no longer repeats the newest rows, rows trimmed from a busy feed can be scrolled back to, rows that arrive while a page loads are kept, and a feed that was off screen during a connection gap reloads when it is opened
- Time filter: a side left empty stays open. It used to become today at 00:00, which could turn "from 10:00" into "00:00 to 10:00"
- `taillight-shipper`: `min_level` takes effect, and an unknown value stops startup. Levels such as `err`, `crit` and pino's numbers keep their severity instead of arriving as INFO, numeric times are read, and a value the shipper cannot read is kept as an attribute
- `taillight-shipper` stops reading while its buffer is full instead of dropping lines, so the program piping into it can wait too. A file that is missing at startup is waited for, as the README said
- AI reports cover the window on their label. A report that waited in the queue, or was started with "Run now", analysed the window that ended when it ran
- AI reports: a cross-host cluster is one signature sent by several hosts in the same 5 minutes. Any 5 minutes with events from two hosts used to be reported as hosts firing the same signature
- AI reports: hours without events show as gaps in the volume timeline, a severity level with no events in the baseline reads "no baseline" instead of "+0.0%", times are UTC as labelled, and the prompts no longer ask the model for per-signature and per-template baselines that it is not given
- A summary digest is no longer skipped for the day because another digest was still being sent, or the server was restarting, in the minute it was due: digests may start up to 5 minutes late, and a channel that is down holds up neither other digests nor the digest's other channels
- "Send now" on a digest no longer cancels the next scheduled one, and says so when a channel did not take it (`502`, `delivery_failed`) instead of always answering success
- "Run now" on an analysis schedule before its time of day covers the period up to yesterday's scheduled time, not one that ends in the future
- A short channel outage no longer drops alerts. When several alerts failed at once, the channel's circuit breaker opened and every alert waiting for a retry, or arriving in the next minute, was given up although the retry schedule had minutes left. They now wait for their next retry
- "Last 1h", "Last 24h" and the other ranges on Home, the hosts page and the summary digests cover the whole range. They used to start at the first full hour, so at 18:14 "last 1h" showed 14 minutes of events against a full previous hour, and a host whose events were older than that was missing from the 1h host list
- After the database connection drops, the live feed and the notification rules also get rows that committed late with a lower ID than one already sent, and every missed row instead of the first 10,000. No row is sent twice
- A browser that falls 512 events behind on a live stream is disconnected and resyncs, instead of silently missing lines. The per-event "dropped" warning is gone: an eviction logs one line, so a slow applog client no longer feeds the log it is reading when the API ships its own logs
- An event whose row could not be loaded because of a database fault is retried for about 20 seconds before it is given up on. It used to be skipped at once, so it was never shown live or checked against notification rules. `taillight_event_fetch_failures_total` counts the rows given up on
- A browser that reconnects while the API is stopping is refused, instead of holding the shutdown open for up to 60 seconds
- One app log entry whose `attrs` Postgres refuses no longer fails its whole ingest batch. Invalid UTF-8 and unpaired surrogate escapes in `attrs` are stored as U+FFFD, a number with more than 16383 fraction digits is refused with a 400 naming the entry, and any other refused entry is skipped and logged while the rest are stored
- Frontend image: the `/api` proxy's DNS resolver is read from the container's `/etc/resolv.conf` at start instead of being hardcoded to Docker's `127.0.0.11`, so `/api` through the frontend container also works under Podman
- `pkg/logshipper`: an empty message ships as `(empty)` and a record with a zero time is stamped with the current time. The ingest API rejects both, and one such entry took its whole batch and the next one with it
- `pkg/logshipper`: `New` returns an error when `Service` or `Component` is over 128 bytes or `Host` over 256, the ingest API's limits, instead of starting a handler whose every batch is rejected
- `pkg/logshipper`: an attr named `source` is no longer silently dropped from the shipped entry
- `pkg/logshipper`: logging a nil pointer that has a `String()` or `Error()` method (a nil `*url.URL`, a typed-nil error) no longer panics in the calling goroutine; the attr ships as `<nil>`
- `pkg/logshipper`: only a 2xx response counts as delivered. A redirect (for example http to https in front of the API) was treated as success, so every entry was lost with no warning and no `SendFailed` count
- `pkg/logshipper`: `New` returns an error when `Config.Host` is empty and the system hostname cannot be resolved, instead of shipping entries without a host that the ingest API rejects a whole batch at a time
- `taillight-shipper` creates every handler before it reads stdin or opens a file. A config the library rejects (no resolvable host, empty service, over-long field) now exits 1 with the library's error, instead of exiting from inside the startup loop with the handlers for earlier inputs still running. `taillight-shipper` and `serve` no longer discard the hostname lookup error themselves
- `pkg/logshipper`: a message containing invalid UTF-8 is made valid before the 64 KB cap is applied. JSON encoding turned each invalid byte into a 3-byte replacement character after the check, so the server saw a message over its cap and rejected the whole batch
- `pkg/logshipper`: with `AddSource`, a source path over the ingest API's 256-byte cap is shortened from the front, keeping the file name and line, instead of getting the whole batch rejected
- `pkg/logshipper`: an entry whose encoded attrs exceed the ingest API's 64 KB cap ships with an `{"_attrs_dropped_bytes":<size>}` stub in their place, counted in `EncodeFailed()`. One log call with a large attr (a response body, a stack trace) used to get its whole batch rejected
- `pkg/logshipper`: attrs added with `With` before `WithGroup` stay outside the group (`With("a", 1).WithGroup("g").Info("m", "b", 2)` ships `{"a":1,"g":{"b":2}}`, not `{"g":{"a":1,"b":2}}`), and a group with no attrs is not emitted. The package suite now runs `testing/slogtest`; its one expected failure is the zero record time, which the handler stamps because the ingest API requires a timestamp
- `pkg/logshipper`: `Shutdown` returns its context's error when the context expires, even while a `Handle` call is stuck in user code (`Redact`, a `LogValuer`, `MarshalJSON`). It used to block indefinitely, and so did every other `Shutdown` caller and every `Handle` call made while it waited, including one made from inside such a callback. `Handle` calls during that wait are now dropped and counted in `Dropped()`
- App log ingest replaces NUL bytes in entry fields and attrs with U+FFFD. Postgres cannot store them, so one such entry used to fail the whole batch insert with a 500
- `pkg/logshipper`: group attrs are no longer written into a `map[string]any` attr with the same key as a later `WithGroup`. That mutated the caller's map and could crash with a concurrent map write. A key used as both a value and a group keeps both: the value moves into the group as `_value`
- `pkg/logshipper`: group attrs that share a key merge instead of the last one replacing the rest
- `pkg/logshipper`: invalid UTF-8 in `Service`, `Component` and `Host` is replaced before the length checks in `New`. JSON encoding could otherwise take a field over the ingest API's cap after `New` accepted it, and every batch would be rejected
- `pkg/logshipper`: a flush makes one request while the endpoint is failing, so an unreachable endpoint costs one `SendTimeout` per flush instead of two. The batch that was due waits for the next flush and gets one send. The shutdown drain still sends it
- `pkg/logshipper`: the shutdown drain writes a warning to stderr when its context expires with entries unsent
- `taillight-shipper` logs entries that failed to ship at shutdown, not just dropped ones
- `pkg/logshipper`: a batch the ingest API rejects with a 4xx (other than 401, 408 and 429) is counted in `SendFailed()` and dropped without a retry. It used to be kept and resent merged with the next batch, which the server rejected for the same reason, so one bad batch took the next one with it. Network errors, timeouts, 401, 408, 429 and 5xx still get one retry; a 401 is included because the ingest API also answers it when the API key lookup fails
- `pkg/logshipper`: no request carries more than 1,000 entries, the ingest API's cap. The shutdown drain sent everything still buffered in one request (1,024 entries with a full default buffer), a retried batch was resent merged with the next one, and `BatchSize` was not capped; each case got the whole request rejected. The drain and retries now go out in chunks of at most `BatchSize`, `New` clamps `BatchSize` to 1,000, and once the `Shutdown` context expires the drain stops sending and counts the rest in `SendFailed()`
- `pkg/logshipper`: no request body exceeds the ingest API's 5 MB cap. Batches were closed by entry count only, so 100 entries with 60 KB messages made a 6 MB request that was answered 413 and lost in full. A batch now also closes before the next entry would take its encoded body over 4 MB; each entry is encoded once, when the shipper's goroutine receives it, so the size is exact
- Python SDK: `TaillightHandler` raises `ValueError` at construction when no `host` is passed and `socket.gethostname()` returns an empty string, instead of shipping entries without a host that the ingest API rejects a whole batch at a time
- **Editing a notification channel overwrote its secrets with the `********` mask**: the edit form is filled from the redacted read and posted it back, so an ntfy token or webhook header was saved as the placeholder and delivery auth silently broke, and every Slack/webhook edit forced the URL to be re-entered. Updates now keep the stored value for any secret sent back masked, and create/update responses are redacted like reads
- **Analysis reports were written from a truncated prompt**: a prompt over `analysis.num_ctx` was cut by Ollama from the start, system message first, and the corrective retry that followed carried no log data at all, yet the run was stored as completed. The new-signature list, the one unbounded section, is now capped at the 20 with the most severe first-observed sample, with the total stated. Chat calls send `truncate: false` and `shift: false`, so a prompt or reply that outgrows the context fails the run with "report does not fit the model context window" instead. `num_ctx` must now hold the prompt and the reply, thinking tokens included
- Syslog analysis now flags every failed enrichment lookup (sample messages, volume timeline, top programs/facilities, Juniper references) as unavailable in the prompt instead of silently dropping the section, and a dead context at any of those steps fails the run rather than handing the model a hollow data set
- **Analysis reports were near-unreadable in email**: findings are now separated into one block each (the models emit them on bare consecutive lines, which every renderer collapsed into a single paragraph), inline code dropped its bordered-chip styling (a hostname or signature in nearly every clause turned the brief into a mosaic of boxes), `[CRIT]`/`[WARN]` and the TL;DR status word are tinted, and the email ships a real dark palette plus a `color-scheme` declaration instead of being force-inverted by dark-mode clients. Normalizing the markdown in the analyzer rather than in a renderer means the email, the printed PDF, and the web report view all pick up the fix
- Cross-origin PUT requests were blocked by CORS (`AllowedMethods` omitted PUT), breaking the four admin update endpoints under split-origin dev — salvaged from the stranded June hardening branch
- SMTP notification sends are bounded by the send deadline — a stalled server fails fast instead of hanging the conversation
- LISTEN/NOTIFY connection close race on shutdown removed — the listen goroutine is the connection's single owner
- Notification suppressor memory is bounded: global fingerprint ceiling plus digest-payload trimming for oversized applog events
- `/analysis` routes show the "feature not enabled" view instead of a broken page when analysis is disabled
- `make up` creates `api/config.yml` from the example on first run instead of failing the bind-mount
- **Keyset pagination dropped one event per page boundary** in the srvlog/netlog/applog list endpoints — the next cursor was set to the look-ahead "peek" row, which the strict `<` next-page query then excluded; now uses the last returned row (caught by a new DB integration test)
- Digest notifications rendered "in the last 0 seconds" — the digest window is now set on flush
- Notification rate limiter consumed a token on every retry attempt, abandoning alerts on low-burst channels (e.g. email) after two failures and preventing the circuit breaker from tripping; now gated once per notification with retries bypassing it
- A failing notification channel's multi-minute retry backoff no longer blocks the dispatch worker or delays sibling channels in the same job (delivery runs off the worker)
- Send-on-closed-channel panic in the auth touch worker during graceful shutdown (shutdown reordered + touch path made structurally panic-safe)
- Notification rule level/severity/facility are validated up front (clear 400) instead of surfacing an opaque 500 from the DB constraint; the applog level filter now fails closed on an unrecognised level
- Docker entrypoint now fails fast when all migration attempts fail, instead of booting against a half-migrated schema
- Nested config secrets (`smtp.password`, `netbox.token`, `ldap.bind_password`, `logshipper.api_key`) are now overridable via environment variables as documented
- Final notification audit-log row now survives shutdown (recorded on a detached context)
- SSE handlers flush headers on connect, so `EventSource` `onopen` fires immediately on a quiet stream instead of after the first heartbeat
- Reduce disconnect banner flicker on wake from sleep (visibility-aware reconnect, 5s grace period)
- Register export routes before `/{id}` to prevent param capture
- Cursor pagination off-by-one, missing `rows.Err()`, health timeout
- Increase SSE subscription buffer to reduce dropped events
- Gate device SSE behind initial fetch to fix event ordering
- Suppress context canceled errors from client disconnects
- Restore meta cache triggers removed in hardening migration
- Move continuous aggregate refresh to app startup (CALL cannot run in migration tx)
- Optimize slow top-messages query on device pages
- Use indexed `received_at` for applog device last-seen query
- Remove `omitzero` from AppLogEvent to fix frontend crash
- Query `last_seen` from events table instead of stale meta cache
- Skip browser notifications for backfilled events older than 30s
- Clear conflicting severity/level filter params on change
- Set PGDATA to match volume mount, preventing data loss
- Use dvh for mobile viewport to pin header and status bar
- Set Prism global before loading language components (vite 8)
- Make text selection visible in login input fields
- Treat 502-504 gateway errors as connection failures on home page
- Show friendly connection error on home page when API is down
- Update nginx SSE paths to srvlog/netlog/applog
- Query analysis meta caches by `(column_name, value)` instead of bare hostname
- Treat msgid `-` as RFC 5424 NIL so events fall through to `msg_pattern`
- Stop annotating hostnames with "(inferred from hostname)" in analysis reports

### Security

- A session or API key that is being created while an LDAP login takes over the same-name account is refused, so the previous holder keeps no access to the row
- Netbox lookup errors in `GET /api/v1/netlog/{id}/netbox` are now `timed out` or `request failed`; the detail, which names the Netbox address, is logged only
- The example reverse proxies and the bundled frontend proxy overwrite `X-Real-IP`, `X-Forwarded-Proto` and `X-Request-ID` on the stream routes too, so a client can no longer supply its own values there
- An API key needs the `read` scope for `GET /api/v1/auth/me` and `GET /api/v1/auth/keys`, and user management is session-only. A local user who is not an admin can now change their own password; the route used to refuse them. **Upgrade:** automation that manages users with an admin key must use an admin session or `taillight useradd`
- Device log pages reload their history when the live stream reports a gap (a `resync` or a long outage), as the feed pages already did. A live stream that drops soon after connecting now backs off instead of reconnecting every second; the backoff resets once a connection has stayed up for 30 seconds
- A webhook's custom template that fails on an event's fields, and a permanent SMTP refusal at the end of a message, now fail only that notification and no longer count toward the channel's circuit breaker
- An LDAP login that takes over a same-name local or OIDC account ends that account's sessions and API keys and clears its local password and OIDC link; an OIDC login no longer refreshes a row LDAP has taken over. Migration 000029 cleans rows taken over before this change that still have an OIDC link. **Upgrade:** a person moving from a local account to LDAP logs in again and creates new API keys. Rows with `auth_source = 'ldap'` and a non-empty `password_hash` were local accounts taken over earlier; review them by hand
- rsyslog stores an event whose sender timestamp Postgres refuses, or which falls outside UTC years 1 to 9998, with the receive time as `reported_at`, and drops hostnames and programnames over 255 bytes and syslog tags over 512, so one bad message can no longer hold a feed's database queue. The insert templates call `safe_reported_at()` from migration 000025: run migrations before deploying an rsyslog config that uses them. Under docker compose, rsyslog now starts once the API is healthy, which means migrated
- Admin-scope API keys grant admin only while their owner is an admin, and a user losing admin in LDAP or OIDC has their admin-scope keys revoked. LDAP and OIDC sessions last 12 hours (local sessions keep 30 days), and a directory that refuses a user after a correct password ends that user's sessions and clears admin. **Upgrade:** migration 000026 shortens existing LDAP and OIDC sessions to 12 hours, so those users log in again; admin-scope keys owned by non-admin accounts stop granting admin
- API keys can no longer mint API keys (`POST /api/v1/auth/keys` is session-only), read and ingest keys can no longer change their owner's email, preferences or keys, and revoking another user's key requires the admin grant
- SSE streams end after about five minutes and the client reconnects through authentication, so a revoked key, ended session or deactivated user stops receiving events within that bound. A resume that cannot replay everything it missed gets a `resync` event, and the web UI then reloads history. Other SSE consumers must reconnect on a clean end of stream
- Notification channels: the URL guard refuses any address it cannot classify, including IPv6 zone literals, when saving, sending and following redirects. Channel reads mask the webhook `template`, the ntfy `topic`, credentials in an ntfy `server_url` (now rejected on save) and secret keys in any letter case, and a masked secret is kept on edit only while the destination is unchanged. Rotate credentials previously stored in those fields
- Startup fails when a boolean setting is not one of `true`, `false`, `1`, `0`, `t`, `f` (any capitalisation `strconv.ParseBool` accepts), instead of reading it as false
- HTTP metrics label methods outside the standard set as `OTHER`. Applog ingest counts attrs numbers at their stored length against the 64 KB cap, limits exponents to -400..400, and rejects timestamps outside UTC years 1 to 9998; a response that fails to encode now returns 500 instead of an empty 200
- Case-insensitive search filters run in linear time, and an SSE client whose queued events pass 16 MiB is disconnected
- The ingest NOTIFY payload carries the row's `received_at`, and the ingest bridge fetches each row from its own chunk instead of every retained chunk (migration 000027). **Upgrade:** deploy the API with or before the migration; to roll the API back past it, migrate down first
- Log reads (lists, stats, exports and the analysis report and scope-picker reads) use their own connection pool (`db_read_max_conns`, default 20) and a limit of four in flight per user, so they cannot starve authentication, ingest or `/health`. Anonymous reads get the same limit per client IP when `real_ip_header` is set; without it the client IP may be the reverse proxy's, so anonymous reads are bounded by the read pool only. A credential lookup that fails for any reason other than an unknown credential answers 503 `auth_unavailable` instead of 401. List search requires `from` and a window of 31 days or less (the web UI sends the last seven days); a stream search without `from` backfills 24 hours, and a stream search's backfill and resume never reach back more than 31 days. Size Postgres `max_connections` for both pools
- Netlog and srvlog list rows cap `message` at 4096 bytes and `raw_message` and `structured_data` at 1024 bytes, with `truncated` set; detail, export and SSE keep full text. Volume stats return the 50 largest hosts plus `other` (and `totals_only=true` for totals alone), `GET /api/v1/stats/hosts` pages with server-side search, filter and sort, and the notification log leaves out payloads over 8 KB (`payload_truncated`). Deploy the API and web UI together
- Analysis prompts cut sender hostnames and programs to 64 characters and cluster lists to the 10 busiest names, report scope checks match the full host and service caches exactly, and Netbox enrichment looks up at most 32 entities per event, eight at a time
- Directory login denials run the same password-hash work as local ones, the OIDC post-login redirect refuses backslashes and control characters, and LDAP login has a 10-second budget before falling back to local accounts. `taillight-shipper` truncates lines over 1 MiB instead of stopping, ships a truncated line at WARN with `truncated=true`, and exits non-zero when reading stdin fails
- The bundled rsyslog noise rules that match message text now also require programname `-`, so another daemon's event quoting the same text is stored
- `taillight-shipper` with `tls_skip_verify` uses the library's HTTP client instead of its own, which followed redirects (turning the POST into a GET and replaying the API key to same-domain targets) and had no TLS 1.2 minimum
- Malformed webhook/Slack URLs no longer leak the secret URL into the notification log via the wrapped parse error (extends the existing transport-error redaction); CSP gains `base-uri 'self'` and `form-action 'self'` on the API/docs/print surfaces; `bodyclose`/`nilerr`/`sqlclosecheck`/`rowserrcheck` added to the lint gate (salvaged from the stranded June hardening branch)
- Auth-UX hardening: a mid-session 401 invalidates auth state and redirects to `/login` instead of leaving stale authenticated UI rendered; logout clears in-memory log buffers and stream cursors; the `/notifications` page requires login (was publicly reachable); admin routes get a router-level guard
- Analyzer prompts delimit and sanitize untrusted log text (prompt-injection hardening); failed analysis reports no longer expose the internal Ollama URL or upstream error body
- `trusted_proxies` CIDR allowlist for real-IP resolution; login rate limiting keys on the raw TCP peer
- `Content-Security-Policy-Report-Only` header on the SPA shell (promotion to enforcing once the two inline scripts are externalized)
- `.env.example` defaults `AUTH_ENABLED=true` so the quickstart no longer disables auth by copy-paste
- gosec G201/G202 SQL-injection detectors enabled in the lint gate (note: they only see `database/sql` sinks, not pgx — belt-and-suspenders, not full coverage)
- Replace the deprecated, spoofable chi `middleware.RealIP` (GHSA-3fxj-6jh8-hvhx / GHSA-rjr7-jggh-pgcp / GHSA-9g5q-2w5x-hmxf) with a config-driven, safe-by-default client-IP resolver. The real client IP (used for login rate-limiting, `applog_events.source_ip` attribution, and the demo write gate) is now read only from the trusted `real_ip_header` when set, otherwise from the TCP peer — forwarded headers are no longer trusted unconditionally. **Behavior change:** deployments behind a reverse proxy must set `real_ip_header` (e.g. `X-Real-IP`) or every client is attributed to the proxy's IP, collapsing per-IP login rate-limiting into one bucket. Bumps `github.com/go-chi/chi/v5` to 5.3.0
- Require Go 1.26.4, resolving the `net/textproto` standard-library advisory GO-2026-5039 (`govulncheck` now reports no vulnerabilities in called code)
- Block the IPv4 "this host" range (`0.0.0.0/8`) and unspecified addresses (`0.0.0.0`, `::`) in the SSRF webhook guard, with a stdlib classification catch-all that also normalises IPv4-mapped IPv6 (e.g. `::ffff:127.0.0.1`)
- Redact secret webhook/Slack/ntfy URLs from transport errors before they are persisted to the notification audit log or shipped via application logs
- Block IPv6 ULA in SSRF check
- Fix email subject templating injection
- Fix rate limiter race condition
- Fix bcrypt init safety and CreateKey encoding
- Fix ntfy header injection
- Update npm deps to resolve security vulnerabilities
- Bump `golang.org/x/crypto` to v0.52.0 for CVE fixes

## [0.1.0] - 2026-03-11

Initial open-source release. Taillight was developed as an internal tool before
being open-sourced; the git history was reset prior to the public release.

### Added

- Real-time srvlog streaming via SSE with per-client server-side filtering
- Application log ingestion over HTTP (`POST /api/v1/applog/ingest`)
- Dashboard with aggregated volume charts and selectable time ranges
- Device-level log views with per-host statistics
- Cursor-based pagination for historical log browsing
- Notification engine with burst detection, cooldown, and rate limiting
- Slack, webhook, and email notification backends
- SSRF-safe webhook delivery with DNS rebinding protection
- Session-based authentication with bcrypt password hashing
- API key authentication with scoped access control (read, ingest, admin)
- Login rate limiting and session management
- Security headers middleware (CSP, HSTS, X-Frame-Options)
- Prometheus metrics endpoint with HTTP middleware instrumentation
- TimescaleDB hypertables for srvlog and applog events
- Docker Compose setup with rsyslog, TimescaleDB, Go API, and Vue frontend
- CLI commands: serve, migrate, loadgen, applog-loadgen, useradd, apikey, import
- taillight-shipper: standalone log file tailer for ingest API
- logshipper: slog handler for shipping app logs to the ingest endpoint
- Multiple color themes (dark, light, nord, dracula, solarized, monokai, gruvbox)
- Vue 3 frontend with Tailwind CSS and real-time EventSource integration

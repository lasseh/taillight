# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/).

Releases are tagged `vX.Y.Z` ([semver](https://semver.org/)). The
**[Unreleased]** section accumulates changes as they land on `main`; cutting a
release moves its entries under a new `## [vX.Y.Z] - YYYY-MM-DD` heading.
`make release` drives the process — see [CONTRIBUTING.md](CONTRIBUTING.md).

## [Unreleased]

<!-- What someone who runs or uses Taillight notices, under Added/Changed/
     Removed/Fixed/Security. Put anything they have to do under Upgrading.
     Leave out refactors, tests and CI. When cutting a release, move the
     entries under a new "## [vX.Y.Z] - YYYY-MM-DD" heading. -->

### Upgrading

- An API key with the `admin` scope that belongs to an LDAP or OIDC account now stops working 30 days after its owner's last login, and works again when they log in. An admin who is removed from the directory loses such a key this way. For automation that needs an admin key, make the key with a local account. Keys with only `read` or `ingest` are not affected.
- Behind the bundled frontend, all users share one login limit until the API knows about it. Copy `REAL_IP_HEADER=X-Real-IP` and `TRUSTED_PROXIES=frontend` from `.env.example` into your `.env`. A new install has them.
- Migration 000033 drops the unused `search_vector` column from `applog_events`. A build from before v0.2.0 still searches with it, so after a rollback that far, application log search finds nothing.
- A reverse proxy in front of Taillight must pass on the `Host` header, with the port if it is not the default one. Without it, logging in over plain HTTP can now answer 403. The bundled `frontend/nginx.conf` and `docs/nginx-reverse-proxy-docker.conf` do this. If your web UI is on another origin than the API, that origin must be in `cors_allowed_origins`.

### Changed

- `TRUSTED_PROXIES` and `trusted_proxies` also take host names, such as a Docker Compose service, and `.env.example` now trusts the bundled frontend.
- Alerts over a channel's rate limit are no longer lost. The channel sends them as one message a minute, which gives their number, the rules and hosts, and the most severe event. The same goes for alerts past the first 20 that wait while a channel is down. Scheduled summaries and analysis reports are no longer limited.
- When a rule tracks more than 10,000 hosts, new ones share one alert and its digests. Before, they were dropped without a trace.
- The notification log shows a general reason for a failed attempt, such as `connection failed`. The full error, which can name internal hosts, is in the server log.
- Application log ingest answers 202 instead of 400 for `attrs` that are too large or hold a number the database cannot store. It stores `_attrs_dropped_bytes` in their place and keeps the entry and the rest of the batch. The API logs a warning.
- ntfy messages for application logs now show the error behind the event, from its `err` or `error` attribute.

### Fixed

- A burst of thousands of made-up host names no longer pushes the real devices out of the filter suggestions.
- The volume charts stay readable when a host or service is named `x`, `total` or `constructor`.
- A syslog message from a link-local IPv6 address no longer stops its feed. The change is in `rsyslog/conf.d/01-templates.conf`. Logging in and sending application logs from such an address work too.
- `taillight-shipper` and `pkg/logshipper` send an entry whose time is outside years 1 to 9998 with the current time. Before, the API refused the whole batch.
- Python SDK: a traceback full of quotes or control characters is cut to fit instead of costing the whole batch, and a refused batch at shutdown no longer drops the ones after it.
- Opening many live views with a search no longer takes all database connections from other users. The first query of a stream now counts toward the limit of 4 reads at a time per user.
- After a lost database connection with more than about 20,000 missed syslog messages, some of them no longer show up twice in the live view or alert twice.
- Resetting a password or deactivating an account also stops requests that were already on their way: they can no longer create a session or an API key, or change a password.
- Changing your own password allows as many wrong attempts as the login page, then answers 429. Failed attempts are logged.
- An LDAP login that takes over a username ends the previous holder's access even when that account was created at the same moment.
- Storing a very long application log message no longer keeps the database busy for seconds.
- One sender with many or very long made-up message IDs can no longer fill the memory of the API during an AI analysis.
- In demo mode, visitors behind a reverse proxy can no longer send application logs when `REAL_IP_HEADER` or `TRUSTED_PROXIES` is missing or wrong. Requests with an `X-Real-IP` header are refused.
- The automatic page reload after an upgrade always stays on Taillight's own site.

### Security

- With authentication on, the API refuses changes that a web page on another origin sends with a visitor's browser, also from other hosts under the same domain. SDKs, scripts and API keys work as before.

## [v0.2.0] - 2026-12-24

The first tagged release. New since 0.1.0: the netlog feed, AI analysis reports, mute rules, LDAP and OIDC login, the hosts and feeds pages, scheduled digests and CSV export. Each release now comes with binaries for `taillight` and `taillight-shipper` and a Docker image.

### Upgrading

**From 0.1.0, or any database created before 2026-03-27:** the migrations were renumbered that day, so there is no upgrade path. Start with an empty database and a new `config.yml` made from the example.

**From a later `main`:** the API container runs the missing migrations, up to 000032, when it starts. `docker compose up -d --build` starts everything in the right order. If you deploy the parts yourself, deploy the API first, then the web UI, and the rsyslog config last, because its templates call a function that migration 000025 creates. Without the container, stop the API, run `taillight migrate up --path api/migrations` from a checkout of the tag, and start the new version. The released binaries don't include the migrations.

These now stop startup, so check them first:

- A number, duration or boolean in the config that does not parse. Durations need a unit (`10s`), retention is a whole number of days, 1 or more, and booleans are `true`, `false`, `1`, `0`, `t` or `f`. Before this, `netlog_days: 180d`, `0` or an empty value loaded as 1 day, which became the delete policy, `send_timeout: 10` meant 10 nanoseconds, and an unknown boolean read as false
- `REAL_IP_HEADER` in `.env` without `TRUSTED_PROXIES` (or `trusted_proxies` in `config.yml`). Set it to the reverse proxy's addresses, such as the compose network's subnet
- `ldap.enabled` with an empty `ldap.url`, or an `ldap.user_filter` without exactly one `%s`
- `taillight-shipper` with an unknown `min_level`, no service, no resolvable host, or a service or component over 128 bytes or host over 256

These load, but no longer do what they did:

- **Reverse proxy:** forwarded headers are not trusted by default. Set `real_ip_header` (such as `X-Real-IP`) and `trusted_proxies`, or every client gets the proxy's address and they share one login rate limit
- **LDAP:** `ldap.group_role_map` replaces `ldap.admin_group`. It maps a group, by full DN or bare CN, to `admin` or a regular role. A user in no mapped group can't log in, so without the map no LDAP user can
- **Analysis:** `analysis.schedule_at` and `analysis.feed` are ignored. Create the schedules, and pick who gets the reports, on the Analysis page. `analysis.model` now defaults to `gpt-oss:20b`, which the prompts are tuned for, and `analysis.num_ctx` (default 32768) must hold the prompt and the reply
- **Feed flags:** `features.srvlog`, `features.netlog` and `features.applog` are ignored; all three feeds are always on
- **Database connections:** the API opens up to `db_max_conns` + `db_read_max_conns` + 1, which is 51 with the defaults. Postgres `max_connections` must allow that

After the upgrade:

- LDAP and OIDC sessions last 12 hours. Migration 000026 shortens the existing ones, so users with an older session log in again
- Admin-scope API keys whose owner is not an admin stop granting admin, and API keys can no longer manage users or create keys. Automation that manages users needs an admin session or `taillight useradd`
- An LDAP login that takes over a local or OIDC account with the same name ends that account's sessions and API keys, so a person who moves to LDAP creates new keys. Migration 000029 cleans up accounts taken over earlier that still have an OIDC link. Review the other ones, rows with `auth_source = 'ldap'` and a non-empty `password_hash`, by hand
- Migration 000012 resets the silence and coalesce times of every notification rule to the defaults
- Migration 000022 deletes the analysis schedules and reports of the removed `all` feed
- Rotate credentials that were stored in a webhook `template`, an ntfy `topic` or an ntfy `server_url`. Channel reads used to show them. `server_url` no longer accepts credentials; use the token field

If you have scripts or other clients of the API:

- A list search needs `from`, and a window of 31 days or less
- Netlog and srvlog list rows cut `message` at 4096 bytes and `raw_message` and `structured_data` at 1024, and set `truncated`. Detail, export and the live stream keep the full text
- Live streams end after about five minutes. Reconnect when one ends cleanly, and reload history when a `resync` event arrives
- Volume stats return the 50 largest hosts plus `other`, or only totals with `totals_only=true`
- `GET /api/v1/auth/me` and `GET /api/v1/auth/keys` need the `read` scope, and a credential that can't be checked answers 503 `auth_unavailable`, not 401
- Digests keep a trimmed last event: `message` is cut at 4096 bytes in the default webhook body, a custom webhook template sees nil for `RawMessage` and `StructuredData`, and so does the notification log. The log also leaves out payloads over 8 KB and sets `payload_truncated`

**To go back** to an older version, run `taillight migrate down --steps N` with v0.2.0 first, where N is the number of migrations the older version doesn't have. In the container, add `--path /migrations`. An older version refuses to start against migrations it doesn't have.

**A newer TimescaleDB image** does not upgrade the extension in an existing database. After pulling one, run `ALTER EXTENSION timescaledb UPDATE`, as described in [ARCHITECTURE.md](https://github.com/lasseh/taillight/blob/v0.2.0/docs/ARCHITECTURE.md#docker-compose-development--small-production).

### Added

#### Feeds
- Netlog, a feed for network devices next to srvlog and applog: its own rsyslog port, pages, notification rules and `loadgen-netlog` command
- Feeds page (`/feeds`, header link or `5`) with netlog, srvlog and applog stacked and live, for a vertical monitor. Each feed can be removed from the page, which the browser remembers, and "reset layout" brings them all back
- Filters: `*` wildcards in the host search, an exact severity (`?severity=`) or level (`level_exact`), and clicking a value in the event detail to filter on it. Filters set by a link, such as one severity from a dashboard card, show as a chip that can be removed
- CSV export of filtered results
- Focus mode hides the header and filters
- History scrolls back without growing the browser's memory

#### Mute rules
- Mute rules for netlog and srvlog, for a limited time: a rule matches hostname (exact or `*` wildcard), program and/or message text, has a required reason and its creator, and expires after 24h by default, 7 days at most. Muted events are stored, but skip notification rules and browser push. Scheduled digests and AI analysis still include them
- Mutes tab on the Notifications page, visible to read-only users. Admins can add a mute, expire it in 1h/4h/24h/7d or unmute, and the event detail has a "mute similar" link
- The netlog and srvlog feeds hide muted events by default and count them on a show/hide button
- API: `GET`, `POST`, `PATCH` and `DELETE` on `/api/v1/mute-rules`, `muted_by` on matching events, `hide_muted=true` on the list endpoints, and the metric `taillight_muted_events_total{feed}`

#### Analysis
- AI reports on netlog and srvlog from a local Ollama server, off by default (`analysis.enabled`): daily, weekly and incident reports, run once or on a schedule, for all hosts or selected ones. `analysis.ollama_timeout` (2h) and `analysis.run_timeout` (4h) limit how long one takes
- Applog reports, daily or incident, for the developers who own a service, for all services or selected ones. The caps are set under `analysis.applog`
- `analysis.api: openai` runs reports on an OpenAI-compatible server (LiteLLM, vLLM) with an API key (`analysis.api_url`, `analysis.api_key` or `ANALYSIS_API_KEY`, and `analysis.ca_file` for an internal CA). Ollama stays the default
- Schedules can email the finished report to chosen email channels, and "Export PDF" prints it across A4 pages

#### Login and users
- OIDC single sign-on (`oidc`, off by default) against any OpenID Connect provider, with allowed domains, users and groups, and admin groups. Users are created at first login and never linked to an existing local or LDAP account
- LDAP login for FreeIPA and Active Directory (`ldap`, off by default), with `ldap.ca_bundle` to trust an internal CA
- User management page for admins. A local user can change their own password

#### Notifications
- ntfy as a notification channel
- Scheduled digests of log activity
- Browser notifications, set per user

#### Pages
- Hosts page with status, sparklines, error ratio and filters, and `GET /api/v1/stats/hosts` with search, filter, sort and pages
- Home dashboard: severity timelines, widgets that can be hidden, and counts that link to the matching events
- Device pages: new layout, severity cards that update live, top messages and the host's IP address
- Layouts for phones on every log page
- A banner on every page when the connection to the server is lost

#### Rsyslog
- Event tags from Arista and Cisco go into `msgid`, and more of the message is highlighted
- The bundled config can lower the severity of a message, and can log what its filters drop

#### Operation
- `taillight serve` exports its own logs over OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` is set. `otlp_min_level` / `OTLP_MIN_LEVEL` (default `info`) sets the lowest level, `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` name the source, and `OTEL_SDK_DISABLED=true` turns it off
- Metrics for database queries (`taillight_db_query_duration_seconds`, `taillight_db_query_errors_total`), notification circuit breakers (`taillight_notification_breaker_state`), events given up on (`taillight_event_fetch_failures_total`) and report length (`taillight_analysis_completion_tokens`)
- `demo_mode` blocks every write endpoint
- `taillight-shipper --version`, and `TAILLIGHT_VERSION` in `docker-compose.yml` to stamp the API image
- `pkg/logshipper`: `Config.BlockWhenFull` makes a log call wait for room in the buffer instead of dropping the entry
- JetBrains Mono is served by the frontend, so it works without internet access
- The OpenAPI spec covers every route and names the scope each one needs

### Changed

- **License:** MIT, was GPL-3.0
- Syslog is called srvlog everywhere, and the dashboard is now Volume, with alerts in the settings menu
- App log search matches parts of words in the message and the attrs, in history as in the live feed. A service or host name is no longer found by the search; use their filters
- Filter dropdowns and the report picker search the server for typed text, through a `search` parameter on the meta endpoints and on `GET /api/v1/analysis/hosts` and `/analysis/services`. A list holds the 10000 most recently seen values, and values with no event inside the feed's retention drop out. Values from before the upgrade count as seen at the migration
- The home dashboard asks the database for much less, and its heatmaps refresh every 5 minutes instead of every 30 seconds
- Messages longer than 512 characters and attrs longer than 2048 show as plain text without colours, so one message can't hold up the page. Large attrs are left out of applog lists and live streams
- Events with a `*` in the hostname are dropped by the bundled rsyslog config, because a mute rule would read it as a wildcard. Netlog events of severity crit and worse still reach the critical log
- Notifications: a 400, 413 or 422 answer from Slack, a webhook or ntfy fails only that notification. It is logged as `failed` once, is not retried and does not count toward the channel's circuit breaker, and neither does a custom webhook template that fails on an event. Messages cut to fit Slack, ntfy or email no longer split a character
- Applog ingest accepts more level names (`EMERG`, `ALERT`, `CRIT`, `ERR`, `NOTICE`, `SEVERE` and single letters) and stores them as the five standard levels
- `taillight-shipper` and `pkg/logshipper` refuse a missing service at startup and cut messages that are too long, instead of losing whole batches
- Escape closes every dialog
- Themes: light themes use white cards on grey, and text contrast passes WCAG AA in all themes
- Source paths in the API's logs read `github.com/lasseh/taillight/...` (the `api/` directory) instead of `/src/api/...`

### Removed

- The terminal UI (`taillight-tui`) and the SSH server that hosts it (`taillight-wish`) moved to [their own repository](https://github.com/lasseh/taillight-tui)
- The combined `all` feed in analysis. A report covers one feed
- The feed flags `features.srvlog`, `features.netlog` and `features.applog`. `GET /api/v1/config/features` keeps its shape and always reports the feeds as `true`

### Fixed

#### Feeds and pages
- History pages no longer skip one event at every page boundary
- Scrolling: Back returns to the place you had scrolled to, returning to live and scrolling up no longer repeats rows, rows that arrive while a page loads are kept, and rows trimmed from a busy feed can be scrolled back to
- After a lost connection, a feed reloads what it missed, and says so on the feed it happened to. When the login has run out it goes to the login page, and the login page keeps retrying while the server is away
- After an upgrade, a tab that was left open reloads instead of doing nothing when you open a new page
- Escape and focus mode act only on the feed on screen, and Escape in a dropdown or search field no longer jumps to live
- Time filter: a side left empty stays open, where it used to become today at 00:00
- "Last 1h", "Last 24h" and the other ranges cover the whole range on Home, the hosts page and in digests. They used to start at the first full hour
- Home: the trend no longer shows "NaN%", recent events refill after a break, and the dashboard offers to reset its layout when every widget is hidden
- Device pages: top messages load much faster, totals no longer count the first page twice, and an unknown host no longer has the address "invalid IP"
- Volume page: every tab refreshes while it is open, a slow reply for another range is not drawn, and the rsyslog tab says "no data since" when statistics stop
- Taillight's own metric charts count all growth between snapshots. They showed half the real rate, and a restart showed up as millions of events
- CSV export: a file cut at 100,000 rows says so in its last row, and a database error fails the download
- Forms no longer close when a text selection ends outside them, and a tall form can be scrolled

#### Live streams
- After the database connection drops, live feeds and notification rules get every missed row, including rows that committed late, and none twice
- A browser that falls 512 events behind is disconnected and catches up, instead of silently missing lines
- An event that could not be loaded because of a database fault is retried for about 20 seconds, instead of being skipped at once
- A stream connects at once on a quiet feed, and no longer holds a shutdown open for up to 60 seconds

#### Notifications and digests
- Editing a channel no longer overwrites its secrets with the `********` mask. Saving a rule or an ntfy channel keeps `group_by` and `priority`, which only the API can set
- A short channel outage no longer drops alerts: alerts waiting for a retry keep waiting when the circuit breaker opens. One failing channel no longer delays the others, and a stalled SMTP server fails at the deadline
- Alerts for app logs name both the service and the host in Slack, email and ntfy
- A digest is no longer skipped for the day when another one was being sent, or the server was restarting, at its time. Messages that differ only in a number or an address count as one top issue
- "Send now" on a digest keeps the next scheduled one, and answers 502 `delivery_failed` when a channel did not take it
- A rule with an invalid level, severity or facility is refused with a 400
- Browser notifications are not sent for old events that arrive after a reconnect
- The notification log can be filtered on suppressed entries, and says when it shows only the newest 500

#### Analysis
- A prompt or reply that does not fit the model's context fails the report, instead of being cut and stored as completed
- Reports cover the window on their label, also when they waited in the queue or were started with "Run now"
- Hours without events show as gaps, a level with no baseline says so instead of "+0.0%", and a group of hosts is only reported together when they sent the same signature within 5 minutes
- Data that could not be looked up is marked as unavailable in the prompt instead of silently left out
- Reports are readable in email, also in dark mode
- A schedule can be saved again after one of its channels was deleted (migration 000032)
- The pages show "feature not enabled" when analysis is off, and a failed first load no longer stays on screen

#### Ingest and rsyslog
- One app log entry that Postgres refuses no longer fails its whole batch. NUL bytes and invalid UTF-8 are stored as U+FFFD, a number with more than 16383 fraction digits is refused with a 400, and any other refused entry is skipped and logged
- Docker Compose: logs that rsyslog queued while the database was away survive recreating its container (new volume `rsyslog-spool`)
- The file with critical netlog messages is rotated at 10 MB

#### `taillight-shipper` and `pkg/logshipper`
- `min_level` takes effect. Levels such as `err`, `crit` and pino's numbers keep their severity instead of arriving as INFO, numeric times are read, and a value the shipper can't read is kept as an attribute
- The shipper stops reading while its buffer is full instead of dropping lines, waits for a file that is missing at startup, and logs entries that failed to ship at shutdown. A line over 1 MiB is cut and shipped as WARN with `truncated=true`, and an error while reading stdin gives a non-zero exit code
- One entry no longer costs its whole batch: empty messages, zero times, invalid UTF-8, long source paths and attrs over 64 KB are made to fit the ingest API's limits, and requests stay under 1,000 entries and 5 MB
- Only a 2xx answer counts as delivered. A redirect used to count, so every entry was lost without a warning
- A batch refused with a 4xx (other than 401, 408 and 429) is dropped and counted in `SendFailed()`, instead of being sent again with the next batch
- `New` returns an error for a missing host or a service, component or host that is too long
- `Shutdown` returns when its context expires, sends what is left in allowed sizes, and warns about entries it could not send
- Attrs: `With` before `WithGroup` stays outside the group, groups that share a key merge, an attr named `source` is kept, a nil pointer no longer panics, and a caller's map is no longer changed

#### Operation
- The container stops when the migrations fail, instead of starting on a half-migrated database, and `serve` exits with an error when it can't listen on its port
- Docker Compose passes the secrets in `.env` on to the API, and nested secrets (`smtp.password`, `netbox.token`, `ldap.bind_password`, `logshipper.api_key`) can be set through environment variables. `make up` creates `api/config.yml` on first run
- Docker Compose keeps the database on its named volume, which it used to miss, so data was lost when the container was recreated
- The frontend image finds the API under Podman too, and the images take Alpine's security updates when they are built
- Login says so when the LDAP directory is down, and local accounts still log in. Password resets, deactivations and key revocations report a database error as one
- `PUT` requests from another origin are no longer blocked by CORS
- A request stopped by the 30 second timeout is logged
- A crash during shutdown is fixed

### Security

- The client IP comes from `real_ip_header`, sent by a proxy in `trusted_proxies`, or from the TCP connection. This replaces chi's `middleware.RealIP` (GHSA-3fxj-6jh8-hvhx, GHSA-rjr7-jggh-pgcp, GHSA-9g5q-2w5x-hmxf), which any client could spoof. The bundled proxies overwrite `X-Real-IP`, `X-Forwarded-Proto` and `X-Request-ID` on every route
- API keys can't create keys or manage users, and read and ingest keys can't change their owner's account. Revoking another user's key needs an admin
- An admin-scope key grants admin only while its owner is an admin. LDAP and OIDC sessions last 12 hours, and a directory that refuses a user ends that user's sessions
- An LDAP login that takes over an account ends its sessions and keys, and a session or key being created at that moment is refused
- A revoked key, ended session or deactivated user stops receiving live events within about five minutes
- Login: failed LDAP logins take as long as local ones, the redirect after OIDC login refuses unsafe targets, and the LDAP directory gets 10 seconds before local accounts are tried
- Log reads use their own connection pool (`db_read_max_conns`) and at most four at a time per user, so they can't starve login, ingest or `/health`. Searches run in linear time, and a live client that queues more than 16 MiB is disconnected
- Webhook, Slack and ntfy addresses: the check refuses private, unspecified and unknown addresses, IPv6 included, when saving, sending and following redirects. Channel reads and the notification log no longer show secret URLs, webhook templates, ntfy topics or tokens, and a masked secret is kept only while the destination is unchanged
- Email subjects, email headers and ntfy headers can't be changed by the text of an event
- rsyslog: an event with a time, hostname, program or tag that the database refuses no longer blocks a feed's queue. The noise rules that match message text also require programname `-`
- Netbox errors shown to users no longer name the Netbox address, failed analysis reports no longer name the model server, and log text in analysis prompts is marked as untrusted
- When a session ends, the web UI goes to the login page and clears its log buffers. `/notifications` needs a login, and admin pages need an admin
- `taillight-shipper` with `tls_skip_verify` no longer follows redirects, which could send the API key along, and requires TLS 1.2
- `.env.example` sets `AUTH_ENABLED=true`
- The API sets `base-uri` and `form-action` in its Content-Security-Policy, and the web UI has one in report-only mode
- Requests have a read timeout, HTTP metrics label unknown methods as `OTHER`, and applog ingest limits number exponents to -400..400 and timestamps to years 1 to 9998

### Python SDK

`taillight-sdk` is released on its own, with `py-v*` tags. These changes are in the source but not in 0.1.0, the version on PyPI today:

- Needs Python 3.10 or newer
- `logger.exception()` sends the traceback, as the `exception` attr
- A failed batch is sent once more instead of being dropped, and what is left at exit goes out in requests the server accepts. Entries the server would refuse are made to fit, since one of them took its whole batch with it
- An `endpoint` that is not a URL, or a missing service or host, raises `ValueError` instead of losing every log. Redirects are not followed, and `send_failed` counts entries, not batches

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

[Unreleased]: https://github.com/lasseh/taillight/compare/v0.2.0...HEAD
[v0.2.0]: https://github.com/lasseh/taillight/releases/tag/v0.2.0

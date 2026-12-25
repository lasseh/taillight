# logshipper

`logshipper` is an `slog.Handler` that batches log entries and ships them to a
Taillight applog ingest endpoint over HTTP.

Drop it into any Go application that uses `log/slog` — your existing log calls
become the integration point, no SDK-specific API to learn.

> **Upgrading from an earlier version?** See [MIGRATION.md](MIGRATION.md) for
> the two breaking changes (`New` now returns an error, `APIKey` is now a
> `Secret` type).

## Install

```
go get github.com/lasseh/taillight/pkg/logshipper
```

## Quick start

```go
package main

import (
    "context"
    "log/slog"
    "os"
    "os/signal"
    "time"

    "github.com/lasseh/taillight/pkg/logshipper"
)

func main() {
    handler, err := logshipper.New(logshipper.Config{
        Endpoint:  "https://taillight.example.com/api/v1/applog/ingest",
        APIKey:    logshipper.Secret(os.Getenv("TAILLIGHT_API_KEY")),
        Service:   "my-api",
        Component: "server",
        Host:      "prod-1",
    })
    if err != nil {
        slog.Error("logshipper init failed", "error", err)
        os.Exit(1)
    }

    logger := slog.New(handler)
    slog.SetDefault(logger)

    slog.Info("server starting", "port", 8080)

    // Flush on shutdown.
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
    defer stop()
    <-ctx.Done()

    shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := handler.Shutdown(shutdownCtx); err != nil {
        slog.Error("shutdown error", "err", err)
    }
}
```

## Log locally and ship remotely

Use `MultiHandler` to fan out — e.g. pretty-print to stderr in development
while shipping to Taillight:

```go
shipper, err := logshipper.New(logshipper.Config{
    Endpoint: "https://taillight.example.com/api/v1/applog/ingest",
    APIKey:   logshipper.Secret(os.Getenv("TAILLIGHT_API_KEY")),
    Service:  "my-api",
    Host:     hostname,
})
if err != nil {
    // fall back to stderr-only if the shipper can't start
    return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

logger := slog.New(logshipper.MultiHandler(
    shipper,
    slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}),
))
```

## The `Secret` type

`Config.APIKey` is a `logshipper.Secret` (a named string type) rather than a
plain `string`. Its `String()`, `GoString()`, and `MarshalJSON()` methods all
return `"[REDACTED]"`, so accidental logging via `%v` / `%+v` / `%#v` or JSON
encoding can never leak the token.

String literals convert implicitly, so hardcoded values still work without a
cast:

```go
APIKey: "hardcoded-token",   // OK — untyped string constant
APIKey: logshipper.Secret(apiKeyVar),  // needed for string variables
```

Cast to `string` only at the point of use (the library does this internally
when building the `Authorization` header).

**Caveats.** The redaction is defense against accidental logging, not a
hard sandbox:

- `reflect.ValueOf(sec).String()` returns the underlying string (Go's
  reflect package reads the raw value for `Kind() == String` regardless of
  `Stringer`). Don't pass a `Secret` through anything that reflects on it.
- An explicit `string(sec)` conversion returns the raw value — that's how
  the library itself reads it to build the `Authorization` header.

## TLS for self-signed / internal endpoints

Set `InsecureSkipVerify: true` to skip TLS verification. Intended for
development or internal endpoints with a self-signed cert — do not use
against public endpoints:

```go
handler, err := logshipper.New(logshipper.Config{
    Endpoint:           "https://taillight.internal/api/v1/applog/ingest",
    APIKey:             logshipper.Secret(apiKey),
    Service:            "my-api",
    InsecureSkipVerify: true,
})
```

For stricter setups (custom CA pool, client certs, proxy), build your own
`*http.Client` and pass it via `Config.Client`. When `Client` is set,
`InsecureSkipVerify` is ignored and you own the full TLS configuration.

## Scrubbing sensitive attributes

`Config.Redact` runs for every attr value before JSON marshalling. Return
`nil` to drop the attr entirely. Use it to scrub PII, tokens, session IDs:

```go
handler, err := logshipper.New(logshipper.Config{
    // ...
    Redact: func(key string, v any) any {
        switch key {
        case "password", "token", "authorization", "cookie":
            return "[REDACTED]"
        case "email":
            return maskEmail(v)
        }
        return v
    },
})
```

For sensitive types you control, implement `slog.LogValuer` — `logshipper`
resolves `LogValuer` before calling `Redact`, so you can redact at the type
level without a per-key switch.

## Bounding payload size

A stray `logger.Info("body", req.Body)` can push a multi-megabyte string
into a single log entry. Set `MaxAttrBytes` to cap any string attr at a
safe size:

```go
handler, err := logshipper.New(logshipper.Config{
    // ...
    MaxAttrBytes: 16384, // 16 KB per string attr
})
```

Values that exceed the cap are truncated at a byte boundary and annotated
with `…[truncated]`. Non-string values (numbers, bools, nested groups,
`json.Marshaler` types like `time.Time`) are not affected. This is a safety
net for accidental blowups — use `Redact` if you want per-key control.

`MaxAttrBytes` caps each string value. The ingest API separately caps the
whole encoded attrs object of an entry at 64 KB, whatever `MaxAttrBytes` is
set to. When an entry's attrs encode to more than that, the shipper replaces
them with a stub, `{"_attrs_dropped_bytes":<size>}`, counts the entry in
`EncodeFailed()`, and still ships the message. Set `MaxAttrBytes` well below
64 KB to keep the useful attrs instead of losing all of them.

### Server limits

The taillight ingest API enforces per-request limits; the shipper handles
the ones it can so a single oversized entry never sinks a whole batch:

- **`msg` is capped at 64 KB.** Longer messages are truncated client-side
  (annotated with `…[truncated]`) instead of the server rejecting the batch.
  Invalid UTF-8 is replaced with U+FFFD before the length check, since the
  server measures the decoded message.
- **`attrs` is capped at 64 KB per entry.** Encoded attrs over the cap are
  replaced by an `_attrs_dropped_bytes` stub (see above).
- **`source` is capped at 256 bytes.** With `AddSource`, a longer build path
  is shortened from the front and marked with a leading `…`, so the file
  name and line stay.
- **`msg` and `timestamp` are required.** An empty message ships as `(empty)`
  and a record with a zero time, or one outside UTC years 1 to 9998, is
  stamped with the current time.
- **`Service` is required.** `New` returns an error if `Config.Service` is
  empty, since every shipped entry would be rejected.
- **`Host` is required.** It defaults to `os.Hostname()`; `New` returns an
  error if `Config.Host` is empty and that lookup fails or returns an empty
  name.
- **`Service` and `Component` are capped at 128 bytes, `Host` at 256.** `New`
  returns an error above a cap, since every shipped entry would be rejected.
- **Batches are capped at 1000 entries per request.** `New` clamps a larger
  `BatchSize` to 1000 (the default is 100), and the shutdown drain and
  retries go out in requests of at most `BatchSize` entries.
- **The request body is capped at 5 MB.** A batch is also closed before the
  next entry would take its encoded body over 4 MB, so a burst of large
  entries goes out in several requests. Each entry is encoded once, so the
  size is exact. A single entry too large for a request on its own (which
  the caps above make practically impossible) is dropped and counted in
  `SendFailed()`.

## Config reference

| Field                | Type                            | Default          | Description                                                                                 |
|----------------------|---------------------------------|------------------|---------------------------------------------------------------------------------------------|
| `Endpoint`           | `string`                        | —                | Ingest URL. Must be `http://` or `https://` with a non-empty host. Validated in `New`.      |
| `APIKey`             | `Secret`                        | —                | Bearer token for authentication. Redacted in all string/JSON formatting.                    |
| `Service`            | `string`                        | —                | Required. Service name attached to every entry; `New` returns an error if empty.            |
| `Component`          | `string`                        | `""`             | Optional component label.                                                                   |
| `Host`               | `string`                        | `os.Hostname()`  | Host/instance identifier. `New` returns an error if empty and the hostname lookup fails.    |
| `AddSource`          | `bool`                          | `false`          | Include source `file:line` from the calling function.                                       |
| `MinLevel`           | `slog.Level`                    | `slog.LevelInfo` | Minimum level to ship. Zero value is `LevelInfo`; set `LevelDebug` explicitly to ship everything. |
| `BatchSize`          | `int`                           | `100`            | Flush when batch reaches this size. Clamped to 1000, the ingest API's cap per request.      |
| `FlushPeriod`        | `time.Duration`                 | `1s`             | Flush at least this often.                                                                  |
| `BufferSize`         | `int`                           | `1024`           | Buffered channel capacity. Entries are dropped (and counted) when full.                     |
| `BlockWhenFull`      | `bool`                          | `false`          | Wait for room in a full buffer instead of dropping, until the log call's context is done. For programs that ship other programs' logs; in a service, a slow endpoint would stall the code that logs. |
| `SendTimeout`        | `time.Duration`                 | `30s`            | Per-request HTTP timeout. Enforced whether or not `Client` is set.                          |
| `Client`             | `*http.Client`                  | built-in         | Optional custom HTTP client. If set, `InsecureSkipVerify` is ignored; caller owns TLS.      |
| `InsecureSkipVerify` | `bool`                          | `false`          | Disable TLS certificate verification. Only honored when `Client` is nil.                    |
| `Redact`             | `func(key string, v any) any`   | `nil`            | Called for every attr value before marshalling. Return `nil` to drop the attr.              |
| `MaxAttrBytes`       | `int`                           | `0` (off)        | If >0, truncate any string attr longer than this with a `…[truncated]` suffix. Recommended: `8192`–`16384` in production. |

### Ship everything (including Debug)

The zero-value default is `LevelInfo` — Debug records are filtered at the
shipper. To ship all levels:

```go
handler, err := logshipper.New(logshipper.Config{
    // ...
    MinLevel: slog.LevelDebug,
})
```

## How it works

1. `logshipper.New()` validates the config, builds an HTTP client with sane
   defaults, and starts a background goroutine that drains a buffered channel.
2. Each `slog` call pushes a log entry onto the channel (non-blocking; drops
   if full, counted in `Dropped()`).
3. Entries are flushed as a JSON batch `POST` when the batch is full or the
   flush timer fires.
4. **Failed batches get one retry, unless the server rejected them.** A 4xx
   response other than 401, 408 or 429 means the server rejected the payload,
   so the batch is counted in `SendFailed()` and dropped at once; a resend
   would get the same answer. After a network error, timeout, 401, 408, 429,
   5xx or any other status the batch is retained and resent on its own at the
   next flush, never combined with new entries. A 401 is retried because the
   ingest API also answers it when the API key lookup fails during a database
   failover. If the retry also fails, the batch is counted in `SendFailed()`
   and dropped. The next batch then waits for the following flush instead of
   being sent straight after, so an unreachable endpoint costs one
   `SendTimeout` per flush; that batch gets one send. Peak retained memory is
   `~2 × BatchSize`. The stderr warning for each failure says whether the
   batch will be retried (`will_retry`).
5. `Shutdown(ctx)` marks the handler as closing, takes a write-lock barrier
   so any in-flight `Handle` call completes its channel push before the
   drain begins, then sends the remaining entries in chunks of at most
   `BatchSize` and waits for that to finish or `ctx` to expire. Once `ctx`
   expires the drain sends nothing more and counts the unsent entries in
   `SendFailed()`. `Shutdown` returns `ctx.Err()` on time even
   when a `Handle` call is stuck in user code such as `Redact`; `Handle`
   calls made while it waits are dropped and counted, never blocked.

### Built-in guarantees

- **Bounded send time** — every HTTP request is capped by `SendTimeout`
  (30s default). A hung endpoint cannot stall the drain loop.
- **No Bearer token leak on redirect** — the built-in client sets
  `CheckRedirect` to `http.ErrUseLastResponse`. The redirect response itself
  counts as a failed send, as does any other non-2xx status.
- **No SSRF via malformed endpoints** — `New` rejects any URL whose scheme
  is not `http` or `https`, or whose host is empty.
- **Accurate counters across `With(...)` chains** — `Dropped()`,
  `SendFailed()`, and `EncodeFailed()` aggregate over all handlers derived
  from a single `New` call via `WithAttrs` / `WithGroup`.
- **No lost entries on shutdown** — the write-lock barrier in `Shutdown`
  guarantees that any `Handle` call that passed the closing check has
  completed its channel push before drain begins.
- **Records survive encode errors** — if `json.Marshal` fails on an attr
  value (unsupported type, cycle, etc.), the record still ships with a
  stub `"_encode_error"` attr and `EncodeFailed()` is incremented. Attrs
  over the ingest API's 64 KB cap get an `"_attrs_dropped_bytes"` stub the
  same way. The message and level are preserved; only the attrs payload is
  replaced.
- **Bounded retained memory** — the retry policy holds at most one
  previously-failed batch. There is no unbounded queue growth.

## Observability

```go
handler.Dropped()       // entries dropped due to full buffer or post-shutdown submission
handler.SendFailed()    // entries in batches the server rejected (4xx) or that failed twice in a row
handler.EncodeFailed()  // entries whose attrs failed to JSON-marshal or exceeded 64 KB (still shipped with stub)
```

All three counters are cumulative and shared across every handler derived
from the same `New` call. They are the primary signal for "is the shipper
healthy?" — a non-zero value in any of them during normal operation is
worth investigating (network, payload shape, or buffer sizing).

Internal diagnostics (send-failure warnings) are emitted on **stderr**, not
through `slog.Default()`. This prevents a feedback loop if you set the
default logger to one backed by this shipper.

## Structured attributes

Standard slog attributes are serialized into the `attrs` JSON field:

```go
logger.Info("request handled",
    "method", "GET",
    "path", "/api/users",
    "status", 200,
    "duration_ms", 42,
)
```

This ships as:

```json
{
    "timestamp": "2025-01-15T10:30:00Z",
    "level": "INFO",
    "msg": "request handled",
    "service": "my-api",
    "host": "prod-1",
    "attrs": {
        "method": "GET",
        "path": "/api/users",
        "status": 200,
        "duration_ms": 42
    }
}
```

`WithAttrs` and `WithGroup` work as expected — pre-resolved attributes are
included in every entry from that logger, and groups nest into the attrs
object. Counters and the shutdown flag are shared across the derived
handlers, so `logger.With(...)` does not lose metrics.

# taillight-shipper

A log shipping tool that reads log lines from stdin and/or tails log files, forwarding them to a [taillight](../../) ingest endpoint.

## Modes

| Mode | Command | Description |
|------|---------|-------------|
| Stdin pipe | `./app \| taillight-shipper -c config.yml` | Read lines from a piped process |
| File follow | `taillight-shipper -c config.yml` | Tail one or more log files |
| Both | `./app \| taillight-shipper -c config.yml -t` | Pipe stdin + tail files simultaneously |

Stdin is auto-detected. If stdin is connected to a pipe, it is read. If `files` are configured, they are tailed. Both can run at the same time.

## Build

```sh
make build-shipper
```

## Usage

```
taillight-shipper --config <config.yml> [--tee]
```

| Flag | Short | Description |
|------|-------|-------------|
| `--config` | `-c` | Path to config file (required) |
| `--tee` | `-t` | Tee mode: echo each stdin line to stdout (useful for chaining) |

## Configuration

See [config.example.yml](config.example.yml) for a full example.

```yaml
endpoint: http://localhost:8080/api/v1/applog/ingest
api_key: ""
service: my-app
component: ""
host: ""
batch_size: 100
flush_period: 1s
buffer_size: 1024

files:
  - path: /var/log/myapp/api.log
    service: myapp-api
    component: http
    host: api-prod-1
  - path: /var/log/myapp/worker.log
    service: myapp-worker
    component: jobs
```

| Field | Default | Description |
|-------|---------|-------------|
| `endpoint` | — | Taillight ingest URL |
| `api_key` | `""` | Bearer token for authentication |
| `service` | — | Default service name (used for stdin, fallback for files) |
| `component` | `""` | Default component name |
| `host` | `os.Hostname()` | Host identifier (falls back to system hostname) |
| `batch_size` | `100` | Flush when batch reaches this size |
| `flush_period` | `1s` | Flush at least this often (Go duration) |
| `buffer_size` | `1024` | Lines held per input while requests are in flight |
| `min_level` | `debug` | Lowest level to ship: `debug`, `info`, `warn`, `error` or `fatal`. A plain-text line counts as `info` |
| `tls_skip_verify` | `false` | Skip TLS certificate verification |
| `files` | `[]` | List of files to tail |

Each file entry can override `service`, `component`, and `host`. If omitted, the top-level values are used as defaults.

## Line Parsing

Each line is parsed as JSON first. If that fails, it's treated as plain text with `INFO` level and the current timestamp.

A line longer than 1 MiB is cut to its first 1 MiB, logged as a warning, and shipped as plain text at WARN with `truncated=true`, since the cut line is no longer valid JSON; reading continues with the next line. If reading stdin fails with an error other than end of input, the shipper stops and exits non-zero.

For JSON lines, the following fields are extracted:

| JSON field | Maps to |
|------------|---------|
| `time` or `timestamp` | Record timestamp (RFC 3339, or seconds or milliseconds since 1970) |
| `level` | Log level: any name the ingest API accepts (`DEBUG`, `INFO`, `WARN`, `ERROR`, `FATAL`, and aliases such as `err` and `crit`), or a pino/bunyan number (`10` to `60`) |
| `msg` or `message` | Log message |
| All other fields | Stored as structured attributes |

A `time`, `level` or `msg` in another form is stored as an attribute; the line then gets the current time or `INFO`.

## File Tailing

- **Follow** — continuously reads new lines as they are appended
- **Rotation** — re-opens the file at the same path after logrotate or similar tools rename it
- **Missing files** — waits for the file to appear if it doesn't exist at startup, then reads it from the start
- **Seek to end** — starts reading from the end of a file that exists at startup, only shipping new lines

## When Taillight is slow or down

When the buffer is full the shipper stops reading until there is room, so a burst or a large piped file is not cut short. For a pipe this means that the program writing to it can wait too. A batch that fails twice is discarded and counted, so the wait ends, and lines written during an outage can be lost.

## Shutdown

On `SIGINT` or `SIGTERM`:

1. All goroutines (stdin reader + file tailers) are cancelled
2. Each handler is flushed with a 3-second timeout
3. Any dropped log entries are reported to stderr

## Examples

Ship a process's stdout:

```sh
./my-api | taillight-shipper -c config.yml
```

Ship stdout while keeping terminal output:

```sh
./my-api | taillight-shipper -c config.yml -t
```

Tail multiple log files (no stdin):

```sh
taillight-shipper -c config.yml
```

Pipe stdin and tail files simultaneously:

```sh
./my-api | taillight-shipper -c config.yml -t
# (with files configured in config.yml)
```

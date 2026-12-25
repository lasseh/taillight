"""Taillight applog handler for Python's logging module."""

import atexit
import json
import logging
import queue
import socket
import sys
import threading
import time
from datetime import datetime, timezone
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

# Maps Python log levels to Taillight levels.
_LEVEL_MAP = {
    logging.DEBUG: "DEBUG",
    logging.INFO: "INFO",
    logging.WARNING: "WARN",
    logging.ERROR: "ERROR",
    logging.CRITICAL: "FATAL",
}

# Fields that belong to LogRecord itself, not user-supplied extras.
# Built at import time so the set matches the running Python version.
_RESERVED = frozenset(logging.LogRecord("", 0, "", 0, "", (), None).__dict__)

# Backoff parameters for persistent send failures.
_BACKOFF_INITIAL = 1.0  # seconds
_BACKOFF_MAX = 60.0  # seconds
_BACKOFF_MULTIPLIER = 2.0

# The ingest API's limits. It rejects the whole batch if one entry is over, so
# every entry is made to fit before it is queued.
_MAX_BATCH = 1000
_MAX_MSG_BYTES = 64 * 1024
_MAX_ATTRS_BYTES = 64 * 1024
_MAX_SOURCE_BYTES = 256
_MAX_SERVICE_BYTES = 128
_MAX_COMPONENT_BYTES = 128
_MAX_HOST_BYTES = 256
# A request stops growing at 4 MB. The API refuses a body over 5 MB.
_REQUEST_BYTES = 4 * 1024 * 1024

# How much of a traceback is kept. The rest of the attrs budget is for extras.
_MAX_TRACE_BYTES = 32 * 1024

_TRUNCATION_SUFFIX = "…[truncated]"


def _encode(value: object) -> bytes:
    """Encode value as JSON the API accepts. Unknown types become strings."""
    text = json.dumps(value, default=str, ensure_ascii=False, allow_nan=False)
    return text.encode("utf-8", "replace")


def _head(text: str, limit: int) -> str:
    """Cap text at limit bytes, marking the cut at the end with a suffix."""
    raw = text.encode("utf-8", "replace")
    if len(raw) <= limit:
        return text
    cut = raw[: limit - len(_TRUNCATION_SUFFIX.encode("utf-8"))]
    # errors="ignore" drops a partial character at the cut point.
    return cut.decode("utf-8", "ignore") + _TRUNCATION_SUFFIX


def _tail(text: str, limit: int) -> str:
    """Cap text at limit bytes, keeping the end of it."""
    raw = text.encode("utf-8", "replace")
    if len(raw) <= limit:
        return text
    return "…" + raw[len(raw) - limit + len("…".encode()) :].decode("utf-8", "ignore")


def _encodable(value: object) -> object:
    """Return value, or its str() if it cannot be written as JSON (NaN, a loop)."""
    try:
        _encode(value)
        return value
    except (TypeError, ValueError, RecursionError):
        return str(value)


def _attrs(record: logging.LogRecord) -> dict:
    """Collect the extra= fields, the traceback and the stack of a record."""
    attrs = {k: v for k, v in record.__dict__.items() if k not in _RESERVED}
    trace = {}
    if record.exc_info and record.exc_info[0]:
        text = logging.Formatter().formatException(record.exc_info)
        # The end names the error and the line that raised it.
        trace["exception"] = _tail(text, _MAX_TRACE_BYTES)
    elif record.stack_info:
        trace["stack"] = _tail(record.stack_info, _MAX_TRACE_BYTES)
    try:
        size = len(_encode({**attrs, **trace}))
    except (TypeError, ValueError, RecursionError):
        attrs = {k: _encodable(v) for k, v in attrs.items()}
        size = len(_encode({**attrs, **trace}))
    if size > _MAX_ATTRS_BYTES:
        attrs = {"_attrs_dropped_bytes": size}
        if len(_encode({**attrs, **trace})) > _MAX_ATTRS_BYTES:
            # JSON escapes make a byte of text up to six bytes long.
            trace = {k: _tail(v, _MAX_TRACE_BYTES // 6) for k, v in trace.items()}
    return {**attrs, **trace}


class _NoRedirect(HTTPRedirectHandler):
    """Treat a redirect as an error.

    Following one would repeat the request as a GET without the logs, and send
    the API key to wherever it points.
    """

    def redirect_request(self, *args, **kwargs):
        return None


class TaillightHandler(logging.Handler):
    """Batching log handler that ships entries to a Taillight applog ingest endpoint.

    Logs are buffered in a queue and flushed by a background thread, either when
    the batch reaches ``batch_size`` or every ``flush_interval`` seconds.

    If the queue is full, new entries are silently dropped (non-blocking).

    After construction the handler never raises exceptions to the caller and
    never blocks the application. A batch that fails is sent once more after a
    pause, unless the server refused its content, and is dropped if that fails
    too. A warning is printed to stderr on the first failure.

    Construction raises ``ValueError`` for what could never be delivered: an
    ``endpoint`` that is not an http(s) URL, an empty ``service`` or ``host``
    (``host`` defaults to ``socket.gethostname()``), or a ``service``,
    ``component`` or ``host`` over the server's length limit.

    The traceback of ``logger.exception()`` is sent as the ``exception`` attr.
    Messages over 64 KB are truncated (marked with ``…[truncated]``) and attrs
    over 64 KB are replaced by ``_attrs_dropped_bytes``, rather than letting
    the server reject the whole batch.
    """

    def __init__(
        self,
        endpoint: str,
        api_key: str = "",
        service: str = "",
        component: str = "",
        host: str = "",
        batch_size: int = 100,
        flush_interval: float = 1.0,
        buffer_size: int = 1024,
        timeout: float = 5.0,
    ):
        # Checked before super().__init__() so a rejected handler is never
        # registered with the logging module.
        url = urlsplit(endpoint)
        if url.scheme not in ("http", "https") or not url.netloc:
            raise ValueError("endpoint must be a full URL starting with http:// or https://")
        host = host or socket.gethostname()
        for name, value, limit in (
            ("service", service, _MAX_SERVICE_BYTES),
            ("host", host, _MAX_HOST_BYTES),
            ("component", component, _MAX_COMPONENT_BYTES),
        ):
            if not value and name != "component":
                raise ValueError(f"{name} is required: the ingest API rejects entries without one")
            if len(value.encode("utf-8", "replace")) > limit:
                raise ValueError(f"{name} is too long: the ingest API allows {limit} bytes")
        super().__init__()
        self.endpoint = endpoint
        self.api_key = api_key
        self.service = service
        self.component = component
        self.host = host
        self.batch_size = max(1, min(batch_size, _MAX_BATCH))
        self.flush_interval = flush_interval
        self.timeout = timeout
        self._opener = build_opener(_NoRedirect)
        self._queue: queue.Queue[bytes | None] = queue.Queue(maxsize=buffer_size)
        self._unsent: list[bytes] = []  # left by the thread for shutdown()
        self._shutdown_event = threading.Event()
        self._dropped = 0
        self._send_failed = 0
        self._warned = False
        self._is_shut_down = False
        self._lock = threading.Lock()
        self._thread = threading.Thread(target=self._run, daemon=True, name="taillight-shipper")
        self._thread.start()
        atexit.register(self.shutdown)

    def emit(self, record: logging.LogRecord) -> None:
        """Convert a LogRecord to an ingest entry and enqueue it."""
        try:
            entry: dict[str, object] = {
                "timestamp": datetime.fromtimestamp(record.created, tz=timezone.utc).isoformat(),
                "level": _LEVEL_MAP.get(record.levelno, "INFO"),
                "msg": _head(record.getMessage(), _MAX_MSG_BYTES) or "(empty)",
                "service": self.service,
                "host": self.host,
            }
            if self.component:
                entry["component"] = self.component
            if record.pathname and record.lineno:
                entry["source"] = _tail(f"{record.pathname}:{record.lineno}", _MAX_SOURCE_BYTES)
            attrs = _attrs(record)
            if attrs:
                entry["attrs"] = attrs

            # Encoded here, so that later changes to a logged object do not
            # show and one entry that fails takes no other with it.
            encoded = _encode(entry)
            try:
                self._queue.put_nowait(encoded)
            except queue.Full:
                with self._lock:
                    self._dropped += 1
        except Exception:
            self.handleError(record)

    def _run(self) -> None:
        """Background loop: collect entries and send them in batches."""
        batch: list[bytes] = []
        delay = _BACKOFF_INITIAL
        while not self._shutdown_event.is_set():
            resend = bool(batch)
            batch = batch or self._collect(self.flush_interval)
            if not batch:
                continue
            error, retryable = self._post(batch)
            if not error:
                batch = []
                delay = _BACKOFF_INITIAL
                continue
            if resend or not retryable:
                self._lose(batch)
                batch = []
            self._shutdown_event.wait(delay)
            delay = min(delay * _BACKOFF_MULTIPLIER, _BACKOFF_MAX)
        self._unsent = batch

    def _collect(self, wait: float) -> "list[bytes]":
        """Take the next batch off the queue, waiting at most wait seconds."""
        batch: list[bytes] = []
        size = 0
        deadline = time.monotonic() + wait
        while len(batch) < self.batch_size and size < _REQUEST_BYTES:
            try:
                entry = self._queue.get(timeout=max(0, deadline - time.monotonic()))
            except queue.Empty:
                break
            if entry is None:  # Shutdown sentinel.
                break
            batch.append(entry)
            size += len(entry)
        return batch

    def _post(self, batch: "list[bytes]") -> "tuple[str, bool]":
        """Send a batch. Returns the error, or "", and if a resend can help."""
        req = Request(self.endpoint, data=b'{"logs":[' + b",".join(batch) + b"]}", method="POST")
        req.add_header("Content-Type", "application/json")
        if self.api_key:
            req.add_header("Authorization", f"Bearer {self.api_key}")
        retryable = True
        try:
            with self._opener.open(req, timeout=self.timeout) as resp:
                resp.read()
            return "", False
        except HTTPError as exc:
            exc.close()
            error = f"HTTP {exc.code}"
            # The API also answers 401 while it cannot look the key up.
            retryable = exc.code >= 500 or exc.code in (401, 408, 429)
        except OSError as exc:
            error = str(exc)
        except Exception as exc:
            error = type(exc).__name__  # The text can hold the API key.
        self._warn_once(error)
        return error, retryable

    def _lose(self, batch: "list[bytes]") -> None:
        with self._lock:
            self._send_failed += len(batch)

    def _warn_once(self, reason: str) -> None:
        if self._warned:
            return
        self._warned = True
        print(
            f"taillight-sdk: first send failure ({reason}), "
            f"will retry with backoff — check endpoint and API key",
            file=sys.stderr,
        )

    def close(self) -> None:
        """Called by logging.shutdown(). Flushes and stops the background thread."""
        self.shutdown()
        super().close()

    def shutdown(self, timeout: float = 5.0) -> None:
        """Signal the background thread to stop and drain remaining entries."""
        if self._is_shut_down:
            return
        self._is_shut_down = True
        atexit.unregister(self.shutdown)
        self._shutdown_event.set()
        # Wake the background thread if it's blocked on queue.get() or backoff wait.
        try:
            self._queue.put_nowait(None)
        except queue.Full:
            pass
        self._thread.join(timeout=timeout)
        # Send what is left. After a failure that a resend could solve, the
        # rest is only counted, so that a server that is away does not hold up
        # the exit. A refused batch says nothing about the next one.
        error, away = "", False
        batch = self._unsent or self._collect(0)
        while batch:
            if not away:
                error, away = self._post(batch)
            if error:
                self._lose(batch)
            batch = self._collect(0)

    @property
    def dropped(self) -> int:
        """Number of entries dropped due to a full buffer."""
        with self._lock:
            return self._dropped

    @property
    def send_failed(self) -> int:
        """Number of entries that could not be delivered."""
        with self._lock:
            return self._send_failed

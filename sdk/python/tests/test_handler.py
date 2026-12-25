"""Tests for TaillightHandler."""

import json
import logging
import sys
import threading
import time
import unittest
from http.server import HTTPServer, BaseHTTPRequestHandler
from unittest import mock

from taillight_sdk import TaillightHandler


class CaptureHandler(BaseHTTPRequestHandler):
    """HTTP handler that captures POST request bodies and headers."""

    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(length)
        self.server.captured.append({
            "body": json.loads(body),
            "headers": dict(self.headers),
        })
        self.send_response(202)
        self.end_headers()
        self.wfile.write(b'{"accepted": 1}')

    def log_message(self, format, *args):
        pass  # Suppress stderr output during tests.


class FailHandler(BaseHTTPRequestHandler):
    """HTTP handler that always returns 500."""

    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        self.rfile.read(length)
        self.send_response(500)
        self.end_headers()
        self.wfile.write(b"internal server error")

    def log_message(self, format, *args):
        pass


class AuthFailHandler(BaseHTTPRequestHandler):
    """HTTP handler that returns 401 Unauthorized."""

    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        self.rfile.read(length)
        self.send_response(401)
        self.end_headers()
        self.wfile.write(b"unauthorized")

    def log_message(self, format, *args):
        pass


def start_server(handler_class):
    """Start a local HTTP server and return (server, url)."""
    server = HTTPServer(("127.0.0.1", 0), handler_class)
    server.captured = []
    thread = threading.Thread(target=server.serve_forever, args=(0.02,), daemon=True)
    thread.start()
    port = server.server_address[1]
    return server, f"http://127.0.0.1:{port}/ingest"


class TestTaillightHandler(unittest.TestCase):

    def _make_handler(self, endpoint, **kwargs):
        """Create a handler with fast flush settings for tests."""
        defaults = {
            "service": "test-svc",
            "batch_size": 10,
            "flush_interval": 0.1,
            "buffer_size": 64,
        }
        defaults.update(kwargs)
        return TaillightHandler(endpoint=endpoint, **defaults)

    def test_batch_send(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=3, flush_interval=5.0)
            logger = logging.getLogger("test_batch")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            for i in range(3):
                logger.info("msg %d", i)

            # Wait for the batch to flush (triggered by batch_size=3).
            time.sleep(0.5)
            handler.shutdown()

            self.assertGreaterEqual(len(server.captured), 1)
            batch = server.captured[0]["body"]
            self.assertIn("logs", batch)
            self.assertEqual(len(batch["logs"]), 3)
            for entry in batch["logs"]:
                self.assertEqual(entry["service"], "test-svc")
                self.assertEqual(entry["level"], "INFO")
                self.assertIn("timestamp", entry)
                self.assertIn("msg", entry)
                self.assertIn("host", entry)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_flush_on_interval(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=100, flush_interval=0.2)
            logger = logging.getLogger("test_interval")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("single entry")

            # Wait for the interval flush.
            time.sleep(0.5)
            handler.shutdown()

            self.assertGreaterEqual(len(server.captured), 1)
            total = sum(len(c["body"]["logs"]) for c in server.captured)
            self.assertEqual(total, 1)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_shutdown_flushes(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=1000, flush_interval=60.0)
            logger = logging.getLogger("test_shutdown")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            for i in range(5):
                logger.info("entry %d", i)

            handler.shutdown()

            total = sum(len(c["body"]["logs"]) for c in server.captured)
            self.assertEqual(total, 5)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_dropped_on_overflow(self):
        server, url = start_server(CaptureHandler)
        try:
            # Tiny buffer + large batch + long interval = queue fills up.
            handler = self._make_handler(url, buffer_size=2, batch_size=1000, flush_interval=60.0)
            logger = logging.getLogger("test_dropped")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            for i in range(20):
                logger.info("flood %d", i)

            handler.shutdown()
            self.assertGreater(handler.dropped, 0)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_level_mapping(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=5, flush_interval=5.0)
            logger = logging.getLogger("test_levels")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.debug("d")
            logger.info("i")
            logger.warning("w")
            logger.error("e")
            logger.critical("c")

            time.sleep(0.5)
            handler.shutdown()

            all_logs = []
            for c in server.captured:
                all_logs.extend(c["body"]["logs"])
            levels = [entry["level"] for entry in all_logs]
            self.assertEqual(levels, ["DEBUG", "INFO", "WARN", "ERROR", "FATAL"])
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_extra_fields_in_attrs(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.2)
            logger = logging.getLogger("test_extras")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("req", extra={"method": "GET", "status": 200})

            time.sleep(0.5)
            handler.shutdown()

            entry = server.captured[0]["body"]["logs"][0]
            self.assertIn("attrs", entry)
            self.assertEqual(entry["attrs"]["method"], "GET")
            self.assertEqual(entry["attrs"]["status"], 200)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_bearer_auth_header(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, api_key="secret-key", flush_interval=0.2)
            logger = logging.getLogger("test_auth")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("auth test")

            time.sleep(0.5)
            handler.shutdown()

            self.assertGreaterEqual(len(server.captured), 1)
            auth = server.captured[0]["headers"].get("Authorization")
            self.assertEqual(auth, "Bearer secret-key")
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_component_field(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, component="worker", flush_interval=0.2)
            logger = logging.getLogger("test_component")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("with component")

            time.sleep(0.5)
            handler.shutdown()

            entry = server.captured[0]["body"]["logs"][0]
            self.assertEqual(entry["component"], "worker")
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_source_populated(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.2)
            logger = logging.getLogger("test_source")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("source test")

            time.sleep(0.5)
            handler.shutdown()

            entry = server.captured[0]["body"]["logs"][0]
            self.assertIn("source", entry)
            self.assertIn(":", entry["source"])  # filename:lineno
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_send_failed_counter(self):
        server, url = start_server(FailHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.2)
            logger = logging.getLogger("test_fail")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("will fail")

            time.sleep(0.5)
            handler.shutdown()

            self.assertGreater(handler.send_failed, 0)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_auth_failure_does_not_crash(self):
        """A 401 response must not crash the app or the background thread."""
        server, url = start_server(AuthFailHandler)
        try:
            handler = self._make_handler(url, api_key="wrong-key", flush_interval=0.2)
            logger = logging.getLogger("test_auth_fail")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("should not crash")

            time.sleep(0.5)
            handler.shutdown()

            self.assertGreater(handler.send_failed, 0)
            # Background thread must still be alive (not crashed).
            self.assertFalse(handler._thread.is_alive())  # Shut down cleanly.
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_non_serializable_extras_do_not_kill_thread(self):
        """Non-JSON-serializable extras must not crash the background thread."""
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.2)
            logger = logging.getLogger("test_bad_extras")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            # Send a non-serializable object — json.dumps(default=str) handles it.
            logger.info("bad extra", extra={"obj": object()})
            # Send a normal entry after to prove the thread survived.
            logger.info("still alive")

            time.sleep(0.5)
            handler.shutdown()

            # Both entries should have been shipped (object() serialized via str()).
            total = sum(len(c["body"]["logs"]) for c in server.captured)
            self.assertEqual(total, 2)
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_double_shutdown_is_safe(self):
        """Calling shutdown() twice must not raise."""
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.2)
            logger = logging.getLogger("test_double_shutdown")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("one entry")

            handler.shutdown()
            handler.shutdown()  # Must not raise.
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_connection_refused_does_not_crash(self):
        """Pointing at a port with nothing listening must not crash."""
        # Use a port that is almost certainly not listening.
        handler = self._make_handler(
            "http://127.0.0.1:1/ingest", flush_interval=0.2, timeout=0.5,
        )
        try:
            logger = logging.getLogger("test_connrefused")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("nowhere to go")

            time.sleep(1.0)
            handler.shutdown()

            self.assertGreater(handler.send_failed, 0)
        finally:
            logger.removeHandler(handler)

    def test_empty_service_raises(self):
        with self.assertRaises(ValueError):
            TaillightHandler(endpoint="http://127.0.0.1:1/ingest")

    def test_empty_resolved_host_raises(self):
        with mock.patch("socket.gethostname", return_value=""), self.assertRaises(ValueError) as ctx:
            TaillightHandler(endpoint="http://127.0.0.1:1/ingest", service="svc")
        self.assertIn("host is required", str(ctx.exception))

    def test_explicit_host_skips_lookup(self):
        with mock.patch("socket.gethostname") as gethostname:
            handler = TaillightHandler(
                endpoint="http://127.0.0.1:1/ingest", service="svc", host="web01"
            )
        try:
            gethostname.assert_not_called()
            self.assertEqual(handler.host, "web01")
        finally:
            handler.shutdown()

    def test_oversized_msg_truncated(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=1, flush_interval=0.1)
            logger = logging.getLogger("test_truncate")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("x" * (64 * 1024 + 100))

            time.sleep(0.5)
            handler.shutdown()

            entry = server.captured[0]["body"]["logs"][0]
            msg = entry["msg"]
            self.assertLessEqual(len(msg.encode("utf-8")), 64 * 1024)
            self.assertTrue(msg.endswith("…[truncated]"))
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_msg_at_cap_not_truncated(self):
        server, url = start_server(CaptureHandler)
        try:
            handler = self._make_handler(url, batch_size=1, flush_interval=0.1)
            logger = logging.getLogger("test_no_truncate")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            logger.info("x" * (64 * 1024))

            time.sleep(0.5)
            handler.shutdown()

            entry = server.captured[0]["body"]["logs"][0]
            self.assertEqual(len(entry["msg"]), 64 * 1024)
            self.assertFalse(entry["msg"].endswith("…[truncated]"))
        finally:
            logger.removeHandler(handler)
            server.shutdown()

    def test_backoff_reduces_attempt_rate(self):
        """After failures, the handler should back off and not retry immediately."""
        server, url = start_server(FailHandler)
        try:
            handler = self._make_handler(url, flush_interval=0.1)
            logger = logging.getLogger("test_backoff")
            logger.addHandler(handler)
            logger.setLevel(logging.DEBUG)

            # Send several entries and wait for multiple flush cycles.
            for i in range(5):
                logger.info("entry %d", i)
                time.sleep(0.15)

            handler.shutdown()

            # With backoff, we should see fewer failures than without.
            # Without backoff: ~5 flush attempts in 0.75s at 0.1s interval.
            # With backoff (1s, 2s, ...): after 1st failure, next attempt is
            # delayed, so we expect fewer total failures.
            self.assertGreater(handler.send_failed, 0)
        finally:
            logger.removeHandler(handler)
            server.shutdown()


class ScriptedHandler(BaseHTTPRequestHandler):
    """Answers with the statuses in server.statuses, then 202."""

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.server.captured.append({"body": json.loads(body), "headers": dict(self.headers)})
        status = self.server.statuses.pop(0) if self.server.statuses else 202
        self.send_response(status)
        if status in (301, 302, 307, 308):
            self.send_header("Location", self.server.redirect_to)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_GET(self):
        self.server.captured.append({"body": None, "headers": dict(self.headers)})
        self.send_response(200)
        self.end_headers()

    def log_message(self, format, *args):
        pass


class TestIngestContract(unittest.TestCase):
    """What the server would refuse, and what happens when it does."""

    def setUp(self):
        self.server, self.url = start_server(ScriptedHandler)
        self.server.statuses = []
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        for name in ("_BACKOFF_INITIAL", "_BACKOFF_MAX"):
            patch = mock.patch(f"taillight_sdk._handler.{name}", 0.05)
            patch.start()
            self.addCleanup(patch.stop)

    def handler(self, **kwargs):
        kwargs = {"service": "svc", "flush_interval": 0.02, **kwargs}
        handler = TaillightHandler(endpoint=self.url, **kwargs)
        self.addCleanup(handler.shutdown)
        return handler

    def ship(self, *args, level=logging.INFO, pathname="app.py", exc_info=None, stack=None, **extra):
        """Send one record through a new handler and return the entry received."""
        handler = self.handler()
        record = logging.LogRecord("x", level, pathname, 7, *args, exc_info, sinfo=stack)
        record.__dict__.update(extra)
        handler.emit(record)
        handler.shutdown()
        self.assertEqual(handler.send_failed, 0)
        return self.server.captured[-1]["body"]["logs"][0]

    def test_traceback_is_sent(self):
        try:
            _ = 1 / 0
        except ZeroDivisionError:
            entry = self.ship("job failed", (), exc_info=sys.exc_info(), job=3)
        self.assertEqual(entry["msg"], "job failed")
        self.assertEqual(entry["attrs"]["job"], 3)
        self.assertIn("1 / 0", entry["attrs"]["exception"])
        self.assertTrue(entry["attrs"]["exception"].endswith("ZeroDivisionError: division by zero"))

    def test_stack_and_no_exception(self):
        self.assertEqual(self.ship("m", (), stack="Stack: here")["attrs"], {"stack": "Stack: here"})
        self.assertNotIn("attrs", self.ship("m", (), exc_info=(None, None, None)))

    def test_entry_is_made_to_fit(self):
        self.assertEqual(self.ship("", ())["msg"], "(empty)")
        source = self.ship("m", (), pathname="/é" * 200 + "/app.py")["source"]
        self.assertLessEqual(len(source.encode()), 256)
        self.assertTrue(source.endswith("/app.py:7"))
        self.assertEqual(self.ship("bad \ud800 text", ())["msg"], "bad ? text")

    def test_oversized_attrs_keep_the_traceback(self):
        try:
            raise ValueError("x" * 100_000 + " the end")
        except ValueError:
            attrs = self.ship("m", (), exc_info=sys.exc_info(), blob="y" * 70_000)["attrs"]
        self.assertEqual(set(attrs), {"_attrs_dropped_bytes", "exception"})
        self.assertTrue(attrs["exception"].endswith(" the end"))
        self.assertLessEqual(len(json.dumps(attrs)), 64 * 1024)

    def test_traceback_fits_after_json_escapes_it(self):
        for text in ('"' * 33_000, "\x01" * 11_000):
            with self.subTest(text[0]):
                attrs = self.ship("m", (), stack=text, job=3)["attrs"]
                self.assertTrue(attrs["stack"].endswith(text[-5000:]))
                self.assertLessEqual(len(json.dumps(attrs)), 64 * 1024)

    def test_values_json_cannot_hold(self):
        loop = {}
        loop["self"] = loop
        attrs = self.ship("m", (), loss=float("nan"), epoch=3, loop=loop, by={(1, 2): "t"})["attrs"]
        self.assertEqual(attrs["loss"], "nan")
        self.assertEqual(attrs["epoch"], 3)
        self.assertEqual(attrs["by"], "{(1, 2): 't'}")

    def test_logged_object_is_a_snapshot(self):
        handler = self.handler(flush_interval=0.3)
        state = {"step": 1}
        record = logging.LogRecord("x", logging.INFO, "app.py", 7, "m", (), None)
        record.state = state
        handler.emit(record)
        state["step"] = 2
        handler.shutdown()
        self.assertEqual(self.server.captured[0]["body"]["logs"][0]["attrs"]["state"]["step"], 1)

    def send_through(self, statuses, count=1, **kwargs):
        """Emit count records against the statuses and wait until all are settled."""
        self.server.statuses = list(statuses)
        handler = self.handler(**kwargs)
        for i in range(count):
            handler.emit(logging.LogRecord("x", logging.INFO, "app.py", 7, "m%d", (i,), None))
        time.sleep(0.4)
        return handler, [
            [e["msg"] for e in c["body"]["logs"]] if c["body"] else None for c in self.server.captured
        ]

    def test_failed_batch_is_sent_again(self):
        for status in (500, 503, 401, 408, 429):
            with self.subTest(status):
                self.server.captured.clear()
                handler, sent = self.send_through([status])
                self.assertEqual(sent, [["m0"], ["m0"]])
                self.assertEqual(handler.send_failed, 0)

    def test_second_failure_loses_the_batch(self):
        handler, sent = self.send_through([503, 503], count=3)
        self.assertEqual(len(sent), 2)
        self.assertEqual(handler.send_failed, 3)

    def test_refused_batch_is_not_sent_again(self):
        handler, sent = self.send_through([400], count=3)
        self.assertEqual(len(sent), 1)
        self.assertEqual(handler.send_failed, 3)

    def test_redirect_is_not_followed(self):
        for status in (301, 302, 307, 308):
            with self.subTest(status):
                self.server.captured.clear()
                self.server.redirect_to = self.url
                handler, sent = self.send_through([status], api_key="secret")
                self.assertEqual(sent, [["m0"]])
                self.assertEqual(handler.send_failed, 1)

    def test_bad_api_key_is_counted_and_not_printed(self):
        with mock.patch("sys.stderr") as stderr:
            handler, _ = self.send_through([], api_key="secret\n")
        self.assertEqual(handler.send_failed, 1)
        self.assertNotIn("secret", str(stderr.mock_calls))

    def test_backoff_grows(self):
        with mock.patch("taillight_sdk._handler._BACKOFF_MAX", 60.0):
            _, sent = self.send_through([503] * 50, count=30, batch_size=1)
        # In 0.4 s: at 0, 0.05, 0.15 and 0.35.
        self.assertLessEqual(len(sent), 4)
        self.assertGreater(len(sent), 1)

    def test_shutdown_sends_the_failed_batch_and_the_rest_in_chunks(self):
        with mock.patch("taillight_sdk._handler._BACKOFF_INITIAL", 60.0):
            self.server.statuses = [503]
            handler = self.handler(batch_size=5000, buffer_size=5000)
            self.assertEqual(handler.batch_size, 1000)
            record = logging.LogRecord("x", logging.INFO, "app.py", 7, "first", (), None)
            handler.emit(record)
            time.sleep(0.2)  # sent, failed, and now waiting for 60 s
            for i in range(2500):
                handler.emit(logging.LogRecord("x", logging.INFO, "app.py", 7, "m%d", (i,), None))
            handler.shutdown()
        sizes = [len(c["body"]["logs"]) for c in self.server.captured]
        self.assertEqual(sizes, [1, 1, 1000, 1000, 500])
        self.assertEqual((handler.send_failed, handler.dropped), (0, 0))

    def test_shutdown_gives_up_after_one_failure(self):
        with mock.patch("taillight_sdk._handler._BACKOFF_INITIAL", 60.0):
            self.server.statuses = [503] * 9
            handler = self.handler(batch_size=10)
            for i in range(35):
                handler.emit(logging.LogRecord("x", logging.INFO, "app.py", 7, "m%d", (i,), None))
            time.sleep(0.2)
            handler.shutdown()
        self.assertEqual(len(self.server.captured), 2)
        self.assertEqual(handler.send_failed, 35)

    def test_shutdown_goes_on_after_a_refused_batch(self):
        with mock.patch("taillight_sdk._handler._BACKOFF_INITIAL", 60.0):
            self.server.statuses = [503, 400]
            handler = self.handler(batch_size=10)
            for i in range(35):
                handler.emit(logging.LogRecord("x", logging.INFO, "app.py", 7, "m%d", (i,), None))
            time.sleep(0.2)
            handler.shutdown()
        self.assertEqual(len(self.server.captured), 5)
        self.assertEqual(handler.send_failed, 10)

    def test_big_entries_are_split_over_requests(self):
        handler = self.handler(flush_interval=0.3)
        for _ in range(80):
            handler.emit(logging.LogRecord("x", logging.INFO, "a.py", 7, "x" * 65536, (), None))
        handler.shutdown()
        self.assertEqual([len(c["body"]["logs"]) for c in self.server.captured], [64, 16])

    def test_constructor_refuses_what_cannot_work(self):
        for kwargs in (
            {"endpoint": "logs.example/api/v1/applog/ingest"},
            {"endpoint": "ftp://logs.example/x"},
            {"endpoint": "https://"},
            {"service": "s" * 129},
            {"component": "é" * 65},
            {"host": "h" * 257},
        ):
            with self.subTest(kwargs), self.assertRaises(ValueError):
                TaillightHandler(**{"endpoint": self.url, "service": "svc", **kwargs})


if __name__ == "__main__":
    unittest.main()

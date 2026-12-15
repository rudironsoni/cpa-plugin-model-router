import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler
from socketserver import TCPServer
from pathlib import Path


class MockCPA(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.calls.append(body)
        alias = body["model"]
        fault = self.server.fault
        if fault == "redirect":
            self.send_response(307)
            self.send_header("Location", "/elsewhere")
            self.end_headers()
            return
        if self.path != "/v1/messages" or self.headers.get("x-api-key") != "private-test":
            self.send_error(403)
            return
        self.send_response(200)
        if body.get("stream"):
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            events = [{"type": "message_start", "message": {"model": alias}},
                      {"type": "content_block_delta", "delta": {"type": "text_delta", "text": "OK"}},
                      {"type": "message_delta", "delta": {"stop_reason": "end_turn"}}]
            if fault != "stream":
                events.append({"type": "message_stop"})
            for event in events:
                self.wfile.write(f"data: {json.dumps(event)}\n\n".encode())
            return
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        if body.get("tool_choice"):
            reason = "tool_use"
            content = [{"type": "tool_use", "name": "lookup_code", "input": {"item": "blue"},
                        "id": "" if fault == "tool_call" else "test-id"}]
        else:
            reason = "end_turn"
            data = body["messages"][-1]["content"]
            if isinstance(data, list):
                text = data[0]["content"] if data[0]["tool_use_id"] == "test-id" else ""
                stage = "tool_result"
            else:
                text = data.split()[1]
                stage = "context"
            content = [{"type": "text", "text": "private-response" if fault == stage else text}]
        self.wfile.write(json.dumps({"role": "assistant", "model": alias, "stop_reason": reason,
                                     "content": content}).encode())


class Qualification(unittest.TestCase):
    def cli(self, *args, status=0):
        proc = subprocess.run([sys.executable, Path(__file__).with_name("qualify.py"), *args],
                              env={**os.environ, "CPA_API_KEY": "private-test"},
                              capture_output=True, text=True, timeout=10)
        self.assertEqual(proc.returncode, status, proc.stderr)
        self.assertNotIn("private-test", proc.stdout + proc.stderr)
        self.assertNotIn("private-response", proc.stdout + proc.stderr)
        return json.loads(proc.stdout) if proc.stdout else None

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / "targets.json"
        self.rows = [{"provider": "example", "auth_index": "abc123", "model": m}
                     for m in ("m1", "m2")]
        self.path.write_text(json.dumps(self.rows))
        self.config = self.cli("generate", self.path)
        self.alias = self.config["credential_pools"][0]["alias"]
        self.server = TCPServer(("127.0.0.1", 0), MockCPA)
        self.server.calls = []
        self.server.fault = None
        thread = threading.Thread(target=self.server.serve_forever, args=(0.01,))
        thread.start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(thread.join)
        self.addCleanup(self.server.shutdown)
        self.args = ["run", self.path, "--port", str(self.server.server_address[1]), "--alias", self.alias]

    def test_scoped(self):
        pools = self.config["credential_pools"]
        self.assertNotEqual(pools[0]["alias"], pools[1]["alias"])
        for row, pool in zip(self.rows, pools):
            self.assertEqual(pool["max_attempts"], 1)
            self.assertEqual(pool["targets"], [{"provider": "example", "auth_index": "abc123",
                                                 "models": [row["model"]]}])
        report, = self.cli(*self.args, "--allow-inference")
        self.assertTrue(report["eligible"])
        self.assertEqual(report["model"], "m1")
        self.assertEqual([b["model"] for b in self.server.calls], [self.alias] * 4)
        self.assertGreater(len(self.server.calls[-1]["messages"][0]["content"]), 8192)

    def test_no_accidental_inference(self):
        self.cli(*self.args, status=2)
        self.cli(*self.args, "--allow-inference", "--alias", "unknown", status=2)
        self.path.write_text(json.dumps(self.rows * 2))
        self.cli(*self.args, "--allow-inference", status=2)
        self.assertEqual(self.server.calls, [])

    def test_fail_closed(self):
        for fault in ("redirect", "stream", "tool_call", "tool_result", "context"):
            with self.subTest(fault=fault):
                self.server.calls.clear()
                self.server.fault = fault
                report, = self.cli(*self.args, "--allow-inference", status=1)
                self.assertFalse(report["eligible"])
                self.assertEqual(report["failed_at"], "stream" if fault == "redirect" else fault)
                self.assertEqual(len(self.server.calls), len(report["passed"]) + 1)

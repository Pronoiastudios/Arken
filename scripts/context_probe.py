"""Installed context-rejection recovery and cache evidence; synthetic localhost only.

Run: python3 scripts/context_probe.py
"""

import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading


binary = shutil.which("arken")
assert binary, "arken launcher not found"
root = Path(tempfile.mkdtemp(prefix="arken-context-probe-"))
requests, ordinary, failures = [], [], []
(root / "read.txt").write_text("preserve this tool result\n")


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({"data": [{"id": "test/context", "context_length": 100000}]}).encode())

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        requests.append(req)
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        try:
            assert req["session_id"] == "context_fixture"
            assert req["model"] == "test/context"
            assert "cache_control" not in json.dumps(req)
            usage = {"prompt_tokens": 100, "completion_tokens": 5}
            finish = "stop"
            if not req.get("tools"):
                delta = {"content": "Earlier task decisions preserved."}
            else:
                ordinary.append(req)
                if len(ordinary) == 1:
                    delta = {"tool_calls": [{"index": 0, "id": "read-once", "function": {
                        "name": "read", "arguments": '{"path":"read.txt"}'}}]}
                    finish = "tool_calls"
                elif len(ordinary) == 2:
                    self.event({"error": {"message": "input rejected", "metadata": {
                        "error_type": "context_length_exceeded"}}, "usage": usage})
                    return
                else:
                    calls = [(i, m) for i, m in enumerate(req["messages"]) if m.get("tool_calls")]
                    assert len(calls) == 1
                    i, call = calls[0]
                    assert call["tool_calls"][0]["id"] == "read-once"
                    assert req["messages"][i + 1]["tool_call_id"] == "read-once"
                    assert "preserve this tool result" in req["messages"][i + 1]["content"]
                    delta = {"content": "RECOVERY_COMPLETE"}
                    usage["prompt_tokens_details"] = {"cached_tokens": 0}
            self.event({"choices": [{"delta": delta, "finish_reason": finish}], "usage": usage})
            self.wfile.write(b"data: [DONE]\n\n")
        except Exception as exc:
            failures.append(repr(exc))

    def event(self, data):
        self.wfile.write(("data: " + json.dumps(data) + "\n\n").encode())


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider)
server.daemon_threads = True
threading.Thread(target=server.serve_forever, daemon=True).start()
(root / "config.toml").write_text('api_key = "synthetic-only"\ndefault_model = "test/context"\n'
    'base_url = "http://127.0.0.1:%d"\ncompact_at_tokens = 60000\n' % server.server_port)
(root / "sessions").mkdir()
fixture = root / "sessions" / "context_fixture.jsonl"
records = [{"type": "session", "version": 1, "id": "context_fixture", "cwd": str(root),
            "model": "test/context", "title": "Context fixture"}]
parent = ""
for i in range(10):
    for role in ("user", "assistant"):
        identifier = "%s%d" % (role, i)
        records.append({"type": "message", "id": identifier, "parentId": parent,
                        "message": {"role": role, "text": "earlier synthetic task " * 10}})
        parent = identifier
records.append({"type": "leaf", "targetId": parent})
fixture.write_text("".join(json.dumps(e) + "\n" for e in records))
original = fixture.read_bytes()
env = dict(os.environ, ARKEN_HOME=str(root))
env.pop("OPENROUTER_API_KEY", None)
try:
    run = subprocess.run([binary, "-last"], input="recover this turn\n:tokens\n:q\n", text=True,
                         capture_output=True, cwd=root, env=env, timeout=60)
    assert run.returncode == 0, run.stderr
    output = run.stdout + run.stderr
    (root / "output.txt").write_text(output)
    (root / "requests.json").write_text(json.dumps(requests, indent=2))
    assert not failures, failures
    assert "RECOVERY_COMPLETE" in output, output
    assert "cache 0.0% of reported input (1 calls; 3 unreported)" in output, output
    assert len(ordinary) == 3 and len(requests) == 4, len(requests)
    assert fixture.read_bytes().startswith(original), "original history changed"
    saved = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert sum(e["type"] == "compaction" for e in saved) == 1
    assert sum(e.get("message", {}).get("text") == "recover this turn" for e in saved) == 1
    assert sum(e.get("message", {}).get("role") == "toolResult" for e in saved) == 1
    reopened = subprocess.run([binary, "-last"], input=":tokens\n:q\n", text=True,
                             capture_output=True, cwd=root, env=env, timeout=60)
    assert reopened.returncode == 0, reopened.stderr
    assert "cache 0.0% of reported input (1 calls; 3 unreported)" in reopened.stdout, reopened.stdout
finally:
    server.shutdown()
    server.server_close()
print("PASS: installed recovery, one tool execution, intact original history and cache evidence after reopening")
print("Synthetic evidence:", root)

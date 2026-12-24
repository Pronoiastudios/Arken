"""Installed backend regression probe; only synthetic data and a localhost provider.

Run: python3 scripts/backend_probe.py
"""

import base64
from datetime import datetime, timezone
import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading

from prompt_examples import documented_prompts


binary = shutil.which("arken")
assert binary, "arken launcher not found"
root = Path(tempfile.mkdtemp(prefix="arken-backend-probe-"))
requests, failures = [], []
ordinary = []
png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
(root / "pic.png").write_bytes(base64.b64decode(png))
(root / "read.txt").write_text("exact tool text\n")
arguments = '{\n  "path": "read.txt"\n}'


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({"data": [{"id": "test/backend", "context_length": 1000000, "supported_parameters": ["reasoning"], "reasoning": {"supported_efforts": ["high"], "default_enabled": True}}]}).encode())

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        requests.append(req)
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        try:
            assert req["session_id"] == "backend_fixture"
            assert "cache_control" not in json.dumps(req)
            assert "cache_trace" not in json.dumps(req)
            if not req.get("tools"):
                assert "X-OpenRouter-Metadata" not in self.headers
                assert req["reasoning"]["effort"] == "high"
                assert req["messages"][0]["role"] == "system"
                assert "context summarization assistant" in req["messages"][0]["content"]
                assert "## Constraints and approvals" in req["messages"][0]["content"]
                self.delta({"content": "BRIEF_%d" % len(requests)}, "stop")
            else:
                assert self.headers.get("X-OpenRouter-Metadata") == "enabled"
                ordinary.append(req)
                if len(ordinary) == 1:
                    self.delta({"reasoning_details": [
                        {"type": "reasoning.text", "index": 0, "text": "first block"},
                        {"type": "reasoning.text", "index": 1, "text": "second block"},
                        {"type": "reasoning.encrypted", "index": 2, "data": "synthetic-opaque"},
                    ], "tool_calls": [{"index": 0, "id": "read-call", "function": {"name": "read", "arguments": arguments}}]}, "tool_calls")
                else:
                    calls = [m for m in req["messages"] if m.get("tool_calls")]
                    call = calls[-1]
                    assert call["tool_calls"][0]["function"]["arguments"] == arguments
                    if req["model"] == "test/other":
                        assert not call.get("reasoning_details")
                        assert "Prior assistant reasoning from test/backend" in call["content"]
                        assert "first block" in call["content"] and "second block" in call["content"]
                        assert "synthetic-opaque" not in json.dumps(req)
                    else:
                        assert len(call["reasoning_details"]) == 3
                        assert call["reasoning_details"][2]["data"] == "synthetic-opaque"
                    idx = req["messages"].index(call)
                    assert req["messages"][idx + 1]["role"] == "tool"
                    assert "exact tool text" in req["messages"][idx + 1]["content"]
                    self.delta({"content": "BACKEND_COMPLETE"}, "stop")
                if len(ordinary) == 2:
                    route = {"region": "iad", "attempt": 2, "summary": "discard-route-details",
                             "pipeline": [{"type": "context_compression"}]}
                    self.wfile.write(("data: " + json.dumps({"openrouter_metadata": route}) + "\n\n").encode())
                if len(ordinary) == 3:
                    self.wfile.write(b'data: {"openrouter_metadata":{"attempt":"invalid"}}\n\n')
            self.wfile.write(b"data: [DONE]\n\n")
        except Exception as exc:
            failures.append(repr(exc))

    def delta(self, delta, finish):
        self.wfile.write(("data: " + json.dumps({"choices": [{"delta": delta, "finish_reason": finish}],
            "usage": {"prompt_tokens": 10, "completion_tokens": 4}}) + "\n\n").encode())


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider)
server.daemon_threads = True
threading.Thread(target=server.serve_forever, daemon=True).start()
extension = "  Synthetic configured instructions.\n\n"
(root / "custom instructions.txt").write_text(extension)
(root / "config.toml").write_text(
    'api_key = "synthetic-only"\ndefault_model = "test/backend"\n'
    f'base_url = "http://127.0.0.1:{server.server_port}"\ncompact_at_tokens = 1000\n'
    f'instructions_file = {json.dumps(str(root / "custom instructions.txt"))}\n'
)
# Legacy locations must stay inert: Arken loads instructions only from the file
# named by instructions_file, never from these paths implicitly.
(root / "system-prompt.md").write_text("Synthetic legacy prompt override.\n")
(root / "agents.md").write_text("Synthetic legacy standing preferences.\n")
(root / "AGENTS.md").write_text("Synthetic legacy project instructions.\n")
home = root / "home"
home.mkdir()
(home / "AGENTS.md").write_text("Synthetic legacy home instructions.\n")
# Piped mode resumes the catalogue and effort selected in the TUI.
stamp = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
(root / "models-cache.json").write_text(json.dumps({"catalogFetchedAt": stamp, "models": {
    model: {"model": model, "contextLength": 1000000, "fetchedAt": stamp,
            "supportedParameters": ["reasoning"],
            "reasoning": {"supported_efforts": ["high"], "default_enabled": True}}
    for model in ("test/backend", "test/other")}}))
(root / "sessions").mkdir()
fixture = root / "sessions" / "backend_fixture.jsonl"
session_started = "2001-02-04T00:05:06+02:00"
records = [{"type": "session", "version": 1, "id": "backend_fixture", "cwd": str(root),
            "timestamp": session_started, "model": "test/backend", "title": "Backend fixture"}]
parent = ""
for i in range(100):
    for role in ("user", "assistant"):
        identifier = "%s%d" % (role, i)
        message = {"role": role, "text": "%s %d: %s" % (role, i, "synthetic history " * 5)}
        if i == 0 and role == "user":
            message["images"] = [str(root / "pic.png")]
        records.append({"type": "message", "id": identifier, "parentId": parent, "message": message})
        parent = identifier
records.append({"type": "reasoning_change", "id": "effort", "parentId": parent, "effort": "high"})
fixture.write_text("".join(json.dumps(e) + "\n" for e in records))
env = dict(os.environ, ARKEN_HOME=str(root), HOME=str(home), TZ="UTC")
env.pop("OPENROUTER_API_KEY", None)
try:
    run = subprocess.run([binary, "-last"], input=":compact\n:compact\nprobe\nagain\n:q\n", text=True,
                         capture_output=True, cwd=root, env=env, timeout=60)
    assert run.returncode == 0, run.stderr
    # Reopening in a different local timezone must preserve the saved start fact.
    env["TZ"] = "America/Los_Angeles"
    for model in ("test/other", "test/backend"):
        current = [json.loads(line) for line in fixture.read_text().splitlines()]
        leaf = [e["targetId"] for e in current if e["type"] == "leaf"][-1]
        change_id = "switch-" + model.split("/")[1]
        with fixture.open("a") as stream:
            stream.write(json.dumps({"type": "model_change", "id": change_id, "parentId": leaf, "model": model}) + "\n")
            stream.write(json.dumps({"type": "leaf", "targetId": change_id}) + "\n")
        switched = subprocess.run([binary, "-last"], input="continue\n:q\n", text=True,
                                  capture_output=True, cwd=root, env=env, timeout=60)
        assert switched.returncode == 0, switched.stderr
    current = [json.loads(line) for line in fixture.read_text().splitlines()]
    leaf = [e["targetId"] for e in current if e["type"] == "leaf"][-1]
    with fixture.open("a") as stream:
        stream.write(json.dumps({"type": "compaction", "id": "broken-cut", "parentId": leaf,
                                 "firstKeptEntryId": "absent", "summary": "must not replace history"}) + "\n")
        stream.write(json.dumps({"type": "leaf", "targetId": "broken-cut"}) + "\n")
    original = fixture.read_bytes()
    before = len(requests)
    corrupt = subprocess.run([binary, "-last"], input=":compact\ncontinue\n:q\n", text=True,
                             capture_output=True, cwd=root, env=env, timeout=60)
    assert "kept entry" in corrupt.stdout + corrupt.stderr, corrupt.stdout + corrupt.stderr
    assert len(requests) == before, "corrupt context reached the provider"
    assert fixture.read_bytes().startswith(original), "original history was rewritten"
    (root / "corrupt-context-output.txt").write_text(corrupt.stdout + corrupt.stderr)
finally:
    server.shutdown()
    server.server_close()
(root / "output.txt").write_text(run.stdout + run.stderr)
(root / "requests.json").write_text(json.dumps(requests, indent=2))
assert run.returncode == 0, run.stderr
assert not failures, failures
saved = [json.loads(line) for line in fixture.read_text().splitlines()]
summaries = [e for e in saved if e["type"] == "compaction" and e["id"] != "broken-cut"]
assert len(summaries) == 2, (summaries, run.stderr)
assert all(e.get("model") and len(e.get("summaryPromptHash", "")) == 64 for e in summaries)
assert len(ordinary) == 5, (len(ordinary), run.stderr)
replies = [e for e in saved if e.get("message", {}).get("role") == "assistant" and "rawResponse" in e]
traces = [e["rawResponse"]["cache_trace"] for e in replies]
assert [t.get("prefix") for t in traces] == [None, "same", "same", "messages+settings", "messages+settings"], traces
assert [t.get("previous_id") for t in traces] == [None] + [e["id"] for e in replies[:-1]]
assert traces[1]["attempt"] == 2 and traces[1]["region"] == "iad" and traces[1]["compressed"]
assert "discard-route-details" not in fixture.read_text() and "attempt" not in traces[2]
print("PASS: cache comparisons survive resume, distinguish model switches and isolate router metadata")
assert not any(summaries[0]["summary"] in (m.get("content") or "") for m in ordinary[0]["messages"])
second = [m.get("content") or "" for m in ordinary[0]["messages"] if summaries[1]["summary"] in (m.get("content") or "")]
assert second, "latest compaction summary missing from ordinary context"
assert any("earlier conversation; historical context" in c for c in second), second
orientation = "[Working directory: %s · Session started: 2001-02-03 22:05:06 UTC (Saturday)]" % root
for req in ordinary:
    assert sum(m.get("content") == orientation for m in req["messages"]) == 1, "saved session orientation changed"
assert saved[0]["timestamp"] == session_started, "saved creation timestamp changed"
assert sum(1 for req in requests if not req.get("tools") for m in req["messages"]
           if isinstance(m.get("content"), list) for part in m["content"] if part["type"] == "image_url") == 1
for previous, current in zip(ordinary[:2], ordinary[1:3]):
    assert previous["messages"] == current["messages"][:len(previous["messages"])]
    assert previous["tools"] == current["tools"]
assert ordinary[3]["model"] == "test/other" and ordinary[4]["model"] == "test/backend"
_, embedded = documented_prompts()
for req, prompt in zip(ordinary, ("probe", "probe", "again", "continue", "continue"), strict=True):
    system = [message for message in req["messages"] if message["role"] == "system"]
    assert system == [req["messages"][0]], "expected a single leading system message"
    assert system[0]["content"] == embedded + "\n\n" + extension, "system prompt lost its built-in text or configured extension"
    last_user = next(message for message in reversed(req["messages"]) if message["role"] == "user")
    assert last_user.get("content") == prompt, prompt
for req in requests:
    wire = json.dumps(req)
    assert "Synthetic legacy" not in wire, "legacy instructions loaded implicitly"
    count = 1 if req.get("tools") else 0
    assert wire.count("Synthetic configured instructions.") == count, "configured instructions leaked or repeated"
assert "Synthetic configured instructions." not in fixture.read_text(), "configured instructions leaked into history"
print("PASS: installed repeated compaction, staged image summary and effort, exact tool/reasoning replay, model-switch restoration, stable prefix")
print("PASS: corrupt compaction stops provider requests and preserves original history")
print("PASS: saved session start survives compaction, model changes, and resume in a different timezone")
print("PASS: built-in and configured instructions share one system message across turns and resume")
print("Synthetic evidence:", root)

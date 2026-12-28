"""Installed piped-CLI lifecycle probe; synthetic localhost provider only.

Run: python3 scripts/cli_probe.py

Covers the paths that only exist in `main`: SIGTERM during an in-flight turn,
`:last` reading the active branch, and `-last` resuming a healthy session when
the newest header is damaged. Each check uses its own ARKEN_HOME.
"""

import errno
import http.server
import json
import os
from pathlib import Path
import pty
import shutil
import signal
import subprocess
import tempfile
import threading


binary = shutil.which("arken")
assert binary, "arken launcher not found"
root = Path(tempfile.mkdtemp(prefix="arken-cli-probe-"))


def write_home(name, base_url):
    home = root / name
    home.mkdir()
    (home / "config.toml").write_text(
        'api_key = "synthetic-only"\ndefault_model = "test/cli"\n'
        "base_url = %s\n" % json.dumps(base_url))
    (home / "sessions").mkdir()
    return home


def cli_env(home):
    env = dict(os.environ, ARKEN_HOME=str(home))
    env.pop("OPENROUTER_API_KEY", None)
    return env


class StallingProvider(http.server.BaseHTTPRequestHandler):
    received = threading.Event()
    release = threading.Event()

    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps({"data": [{"id": "test/cli", "context_length": 100000}]}).encode())

    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        self.received.set()
        self.release.wait(30)
        try:
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            self.wfile.write(b"data: [DONE]\n\n")
        except OSError:
            pass


TERMINAL_REPLY = "café \x1b[31mred\x07 \u009b0m"

class IdleProvider(http.server.BaseHTTPRequestHandler):
    catalog_authenticated = False
    chat = None

    def log_message(self, *_):
        pass

    def do_GET(self):
        IdleProvider.catalog_authenticated = self.headers.get("Authorization") == "Bearer synthetic-only"
        self.send_response(200)
        self.end_headers()
        model = {"id": "test/cli", "context_length": 100000,
                 "architecture": {"input_modalities": ["text", "image"]},
                 "supported_parameters": ["reasoning", "tools"],
                 "reasoning": {"supported_efforts": ["high"]}}
        self.wfile.write(json.dumps({"data": [model]}).encode())

    def do_POST(self):
        IdleProvider.chat = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        response = {"choices": [{"delta": {"content": TERMINAL_REPLY}, "finish_reason": "stop"}]}
        self.wfile.write(("data: " + json.dumps(response) + "\n\ndata: [DONE]\n\n").encode())


def serve(handler):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def stop(server):
    server.shutdown()
    server.server_close()


# 1. SIGTERM during a stalled request must settle the turn and exit promptly.
stalling = serve(StallingProvider)
try:
    home = write_home("sigterm", "http://127.0.0.1:%d" % stalling.server_port)
    process = subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, text=True, cwd=str(home), env=cli_env(home))
    try:
        process.stdin.write("probe question\n")
        process.stdin.flush()
        assert StallingProvider.received.wait(20), "provider never received the piped turn"
        # A separate launcher must neither reach the provider nor advance
        # the leaf while this process holds the conversation for a whole turn.
        sessions = list((home / "sessions").glob("*.jsonl"))
        assert len(sessions) == 1, sessions
        original = sessions[0].read_bytes()
        competing = subprocess.run([binary, "-last"], input="competing prompt\n:q\n",
                                   text=True, capture_output=True, cwd=home, env=cli_env(home), timeout=10)
        assert "conversation is busy" in competing.stderr, competing
        assert sessions[0].read_bytes() == original, "competing process changed the active conversation"
        process.send_signal(signal.SIGTERM)
        try:
            code = process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
            raise AssertionError("SIGTERM did not settle the piped turn; stdin kept it blocked")
        stdout, stderr = process.communicate()
    finally:
        StallingProvider.release.set()
        if process.poll() is None:
            process.kill()
            process.wait()
    assert code == 0, (code, stdout, stderr)
    sessions = list((home / "sessions").glob("*.jsonl"))
    assert len(sessions) == 1, sessions
    entries = [json.loads(line) for line in sessions[0].read_text().splitlines()]
    assert any((e.get("message") or {}).get("text") == "probe question" for e in entries), entries
    assert any(e.get("customType") == "turn_outcome" and
               e.get("content", "").startswith("[turn interrupted by user") for e in entries), entries
    resumed = subprocess.run([binary, "-last"], input=":title released after exit\n:q\n",
                             text=True, capture_output=True, cwd=home, env=cli_env(home), timeout=10)
    assert 'renamed to "released after exit"' in resumed.stdout, resumed
    (root / "sigterm-output.txt").write_text(stdout + stderr)
finally:
    StallingProvider.release.set()
    stop(stalling)

# 2. `:last` prints the reply on the active branch, not the last line written.
idle = serve(IdleProvider)
try:
    home = write_home("last", "http://127.0.0.1:%d" % idle.server_port)
    fixture = home / "sessions" / "leaf_fixture.jsonl"


    def message(identifier, parent, role, text):
        return {"type": "message", "id": identifier, "parentId": parent,
                "message": {"role": role, "text": text}}


    records = [{"type": "session", "version": 1, "id": "leaf_fixture", "cwd": str(home),
                "timestamp": "2002-03-04T05:06:07Z", "model": "test/cli",
                "title": "Lifecycle fixture"},
               message("u1", "", "user", "first question"),
               message("a1", "u1", "assistant", "ACTIVE_BRANCH_ROOT"),
               message("u2", "a1", "user", "follow-up"),
               message("a2", "u2", "assistant", "ACTIVE_BRANCH_REPLY"),
               message("tools", "a2", "assistant", ""),
               {"type": "leaf", "targetId": "tools"},
               message("u3", "a1", "user", "parked question"),
               message("a3", "u3", "assistant", "PARKED_BRANCH_REPLY")]
    records.insert(1, {"type": "active_tools_change", "id": "build",
                       "toolsOn": ["bash", "edit", "write"]})
    records[2]["parentId"] = "build"
    fixture.write_text("".join(json.dumps(record) + "\n" for record in records))
    original = fixture.read_bytes()
    run = subprocess.run([binary, "-last"], input=":discuss\n:last\n:q\n", text=True,
                         capture_output=True, cwd=str(home), env=cli_env(home), timeout=60)
    assert run.returncode == 0, run.stderr
    output = run.stdout + run.stderr
    assert fixture.read_bytes() == original, "piped mode overwrote the branch preference"
    assert "piped runs stay in discuss mode" in output, output
    assert "ACTIVE_BRANCH_REPLY" in output, output
    assert "PARKED_BRANCH_REPLY" not in output, output

    # 3. A damaged newest header warns but must not block resuming the healthy one.
    (home / "sessions" / "broken.jsonl").write_text('{"type":"session","id":')
    damaged = dict(records[0], id="broken_body", timestamp="2002-03-04T05:06:07.5Z")
    (home / "sessions" / "broken_body.jsonl").write_text(json.dumps(damaged) + "\n{bad record\n")
    resumed = subprocess.run([binary, "-last"], input=":q\n", text=True,
                             capture_output=True, cwd=str(home), env=cli_env(home), timeout=60)
    assert resumed.returncode == 0, (resumed.returncode, resumed.stdout, resumed.stderr)
    assert "resume:" in resumed.stderr and "broken_body" in resumed.stderr, resumed.stderr
    assert "Lifecycle fixture" in resumed.stdout, resumed.stdout
    (root / "last-output.txt").write_text(output + resumed.stdout + resumed.stderr)

    # 4. Piped stdin can still send the live answer and :last to a terminal.
    terminal_home = write_home("terminal-output", "http://127.0.0.1:%d" % idle.server_port)
    with (terminal_home / "config.toml").open("a") as cfg:
        cfg.write('[models."test/cli"]\nreasoning_effort = "high"\n')
    reader, writer = pty.openpty()
    try:
        try:
            terminal = subprocess.run([binary], input=b"terminal output probe\n:last\n:q\n",
                                      cwd=terminal_home, env=cli_env(terminal_home), stdout=writer,
                                      stderr=subprocess.PIPE, timeout=10)
        finally:
            os.close(writer)
        stdout = bytearray()
        while True:
            try:
                chunk = os.read(reader, 4096)
            except OSError as err:
                if err.errno != errno.EIO:
                    raise
                break
            if not chunk:
                break
            stdout.extend(chunk)
    finally:
        os.close(reader)
    escaped = r"café \x1b[31mred\a \u009b0m".encode()
    assert terminal.returncode == 0 and stdout.count(escaped) == 2, (stdout, terminal.stderr)
    assert b"\x1b" not in stdout and b"\x07" not in stdout and b"\xc2\x9b" not in stdout, stdout

    assert IdleProvider.catalog_authenticated, "first catalog lookup was unauthenticated"
    assert IdleProvider.chat.get("reasoning", {}).get("effort") == "high"
    assert "vision" in [tool["function"]["name"] for tool in IdleProvider.chat["tools"]]
    print("PASS: cold piped request authenticated the catalog and sent vision and reasoning settings")

    raw = subprocess.run([binary, "-last"], input=b":last\n:q\n", capture_output=True,
                         cwd=terminal_home, env=cli_env(terminal_home), timeout=10)
    assert raw.returncode == 0 and TERMINAL_REPLY.encode() in raw.stdout, raw
finally:
    stop(idle)

print("PASS: a competing process cannot advance the leaf; SIGTERM settles the turn and releases the lease")
print("PASS: :discuss preserves the branch preference; :last reads the active branch; damaged headers and bodies do not block resume")
print("PASS: live answers and :last escape terminal controls while redirected output remains raw")
print("Synthetic evidence:", root)

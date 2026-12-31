"""Installed-launcher viewport check. Run: uv run --with pyte scripts/viewport_probe.py

Uses synthetic sessions, a localhost fake provider, and an isolated clipboard.
No real provider requests, tool approvals, or desktop clipboard writes. Retains
its small temporary fixture and terminal trace for inspection after the run.
"""

import base64
import codecs
import fcntl
import http.server
import json
import os
from pathlib import Path
import pty
import select
import shutil
import signal
import struct
import sys
import tempfile
import termios
import threading
import time

import pyte


maintenance_mode = "--maintenance" in sys.argv
audit_mode = "--tui-audit" in sys.argv
hints_mode = "--hints" in sys.argv
branch_mode = "--branch-picker" in sys.argv
recovery_mode = "--recovery" in sys.argv
footer_mode = "--footer" in sys.argv
release_footer = threading.Event()
release_job_reply = threading.Event()
scroll_queue_mode = "--scroll-queue" in sys.argv
release_scroll_queue = {n: threading.Event() for n in (1, 2)}
preferences_mode = "--preferences" in sys.argv
release_preferences = threading.Event()
preferences_output = threading.Event()
launcher_args = [arg for arg in sys.argv[1:] if arg not in ("--maintenance", "--tui-audit", "--hints", "--branch-picker", "--recovery", "--preferences", "--footer", "--scroll-queue")]
binary = shutil.which(launcher_args[0] if launcher_args else "arken")
if not binary:
    raise SystemExit("arken launcher not found")
root = Path(tempfile.mkdtemp(prefix="arken-viewport-probe-"))
requests, clipboard = [], []
finished = threading.Event()
release_summary = threading.Event()
release_permission = threading.Event()
large_reasoning_sent = threading.Event()
release_recovery_output = {n: threading.Event() for n in (3, 6)}
release_recovery_done = {n: threading.Event() for n in (3, 6)}


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        if self.path == "/clipboard":
            self.wfile.write(clipboard[-1] if clipboard else b"")
        else:
            self.wfile.write(json.dumps({"data": [{"id": "test/viewport", "name": "Viewport test", "context_length": 200000,
                "pricing": {"prompt": "0", "completion": "0"}, "supported_parameters": ["reasoning"],
                "reasoning": {"supported_efforts": ["high", "medium", "low"], "default_enabled": True}}]}).encode())

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("content-length", 0)))
        if self.path == "/clipboard":
            clipboard.append(body)
            self.send_response(200)
            self.end_headers()
            return
        requests.append(json.loads(body))
        number = len(requests)
        if recovery_mode and number == 12:
            self.send_response(429)
            self.send_header("Retry-After", "2")
            self.end_headers()
            return
        if recovery_mode and number == 11:
            self.send_response(401)
            self.end_headers()
            self.wfile.write(json.dumps({"error": {"message": "synthetic refusal\nSynthetic provider recovery advice."}}).encode())
            return
        if recovery_mode and number in (1, 7, 8, 9, 10):
            self.send_response(503)
            if number == 10:
                self.send_header("Retry-After", "30")
            self.end_headers()
            self.wfile.write(b'{"error":{"code":503,"message":"synthetic temporary outage"}}')
            return
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        try:
            if scroll_queue_mode:
                assert number in release_scroll_queue, "removed queue item was executed"
                paragraphs = ["SCROLL_PARAGRAPH_%02d" % i for i in range(40)] if number == 1 else []
                self.delta({"content": "\n\n".join(paragraphs + ["SCROLL_RUNNING_%d" % number])})
                while not release_scroll_queue[number].wait(0.04):
                    if finished.is_set():
                        return
                self.delta({"content": "\n\nSCROLL_DONE_%d" % number}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()
            elif footer_mode:
                messages = requests[-1]["messages"]
                last_user = next((m.get("content") for m in reversed(messages) if m["role"] == "user"), "")
                if last_user == "start background job":
                    if messages[-1]["role"] != "tool":
                        command = "echo JOB_ALIVE; while ! test -f job-finish; do sleep .05; done; echo JOB_FINISHED"
                        self.delta({"tool_calls": [{"index": 0, "id": "footer-job", "type": "function", "function": {"name": "bash", "arguments": json.dumps({"command": command, "background": True, "timeout_seconds": 90})}}]}, "tool_calls")
                        cost = 0.02
                    else:
                        self.delta({"content": "BACKGROUND_STARTED"})
                        while not release_job_reply.wait(0.05):
                            if finished.is_set():
                                return
                        self.delta({}, "stop")
                        cost = 0.03
                elif last_user == "start review jobs":
                    if messages[-1]["role"] != "tool":
                        commands = [
                            ("review-long", "echo LONG_JOB; sleep 60", 65),
                            ("review-timeout", "echo TIMEOUT_JOB; sleep 60", 5),
                        ]
                        self.delta({"tool_calls": [
                            {"index": i, "id": ident, "type": "function", "function": {
                                "name": "bash", "arguments": json.dumps({
                                    "command": command, "background": True, "timeout_seconds": timeout,
                                }),
                            }} for i, (ident, command, timeout) in enumerate(commands)
                        ]}, "tool_calls")
                    else:
                        self.delta({"content": "REVIEW_JOBS_STARTED"}, "stop")
                    cost = 0
                elif last_user == "interrupt this turn":
                    self.delta({"content": "INTERRUPT_READY"})
                    while not finished.wait(0.05):
                        self.delta({"content": " working"})
                    return
                else:
                    self.delta({"content": "NEXT_TURN_RUNNING"})
                    while not release_footer.wait(0.05):
                        if finished.is_set():
                            return
                    self.delta({"content": " NEXT_TURN_FINISHED"}, "stop")
                    cost = 0.10
                self.wfile.write(("data: " + json.dumps({"choices": [], "usage": {"cost": cost, "prompt_tokens": 5, "completion_tokens": 2}}) + "\n\ndata: [DONE]\n\n").encode())
                self.wfile.flush()
            elif preferences_mode:
                if requests[-1]["messages"][-1]["role"] != "tool":
                    self.delta({"reasoning": "CONFIG_LIVE_THOUGHT"})
                    self.delta({"tool_calls": [{"index": 0, "id": "preferences-read", "type": "function",
                        "function": {"name": "read", "arguments": json.dumps({"path": "preferences-result.txt"})}}]}, "tool_calls")
                else:
                    self.delta({"content": "\n\n".join("PREFERENCE_PARAGRAPH_%02d" % i for i in range(40))})
                    preferences_output.set()
                    while not release_preferences.wait(0.04):
                        if finished.is_set():
                            return
                    self.delta({"content": "\n\nPREFERENCES_COMPLETE"}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()
            elif recovery_mode:
                if number == 2:
                    self.wfile.write(b'data: {"error":{"code":"server_error","message":"synthetic disconnect"}}\n\n')
                    self.wfile.flush()
                    return
                if number in (3, 6):
                    while not release_recovery_output[number].wait(0.04):
                        if finished.is_set():
                            return
                    self.delta({"content": "RECONNECTED_BEFORE_OUTPUT"} if number == 3 else {"reasoning": "RECOVERY_REASONING_RESUMED"})
                    while not release_recovery_done[number].wait(0.04):
                        if finished.is_set():
                            return
                    self.delta({"content": "RECOVERY_FINISHED" if number == 6 else ""}, "stop")
                elif number == 4:
                    self.delta({"tool_calls": [{"index": 0, "id": "recovery-once", "type": "function", "function": {"name": "bash", "arguments": json.dumps({"command": "printf EXECUTED_ONCE >> recovery-tool.txt; cat recovery-tool.txt"})}}]}, "tool_calls")
                elif number == 5:
                    self.delta({"content": "RECOVERY_PARTIAL", "reasoning": "unfinished synthetic reasoning"})
                    return  # Close without finish/[DONE].
                else:
                    self.delta({"content": "RECONNECTED_BEFORE_OUTPUT" if number == 3 else "RECOVERY_FINISHED"}, "stop")
                if number in (3, 4, 6):
                    usage = {"prompt_tokens": 100, "completion_tokens": 10,
                             "prompt_tokens_details": {"cached_tokens": 0 if number == 3 else 80}}
                    self.wfile.write(("data: " + json.dumps({"usage": usage}) + "\n\n").encode())
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()
            elif audit_mode or hints_mode:
                messages = requests[-1]["messages"]
                last_user = next((m.get("content") for m in reversed(messages) if m["role"] == "user"), "")
                if last_user == "permission audit" and messages[-1]["role"] != "tool":
                    self.delta({"content": "WAITING_FOR_PICKER"})
                    while not release_permission.wait(0.04):
                        if finished.is_set():
                            return
                    command = "echo synthetic"
                    if audit_mode:
                        command += "\n" + ("# " + "detail " * 12 + "\n") * 40 + "echo COMMAND_END"
                    self.delta({"tool_calls": [{"index": 0, "id": "audit-deny", "type": "function",
                        "function": {"name": "bash", "arguments": json.dumps({"command": command})}}]}, "tool_calls")
                elif last_user.startswith("LONG_PASTE_START"):
                    self.delta({"content": f"PASTE_RECEIVED_{number}"}, "stop")
                else:
                    self.delta({"content": "AUDIT_COMPLETE"}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()
            elif maintenance_mode:
                if number in (1, 4):
                    while not finished.wait(0.04):
                        self.delta({"content": "partial brief "})
                else:
                    if number == 2:
                        while not release_summary.wait(0.04):
                            if finished.is_set():
                                return
                    self.delta({"content": "MAINTENANCE_BRIEF" if number == 2 else "QUEUED_COMPLETE"}, "stop")
                    self.wfile.write(b"data: [DONE]\n\n")
                    self.wfile.flush()
            elif number == 1:
                self.delta({"reasoning": "Live synthetic reasoning."})
                self.delta({"content": "CANCEL_PARTIAL_VISIBLE\n\n" + "\n\n".join("Synthetic answer paragraph %d." % i for i in range(8))})
                while not finished.wait(0.04):
                    self.delta({"content": " tail"})
            elif number == 3:
                # Large varied reasoning exercises rendering while generation continues.
                self.delta({"reasoning": "REASON_BEGIN\n\n" + "".join("Let me think about step %d.\n\n" % i for i in range(18550)) + "REASON_END"})
                large_reasoning_sent.set()
                while not finished.wait(0.03):
                    self.delta({"reasoning": " REASON_TAIL"})
            elif number in (4, 5):
                self.delta({"content": "LARGE_BEGIN\n\n" + "".join("Long **Markdown** paragraph %d.\n\n" % i for i in range(1000))})
                while not finished.wait(0.03):
                    self.delta({"content": " LARGE_TAIL"})
            else:
                self.delta({"content": "QUEUED_COMPLETE"}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                self.wfile.flush()
        except (BrokenPipeError, ConnectionResetError):
            pass

    def delta(self, delta, finish=None):
        choice = {"delta": delta}
        if finish:
            choice["finish_reason"] = finish
        self.wfile.write(("data: " + json.dumps({"choices": [choice]}) + "\n\n").encode())
        self.wfile.flush()


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider)
server.daemon_threads = True
threading.Thread(target=server.serve_forever, daemon=True).start()
url = "http://127.0.0.1:%d" % server.server_port
threshold = 2000 if maintenance_mode else 1000000
(root / "config.toml").write_text('api_key = "synthetic-only"\ndefault_model = "test/viewport"\nbase_url = "%s"\ncompact_at_tokens = %d\n' % (url, threshold))
if preferences_mode:
    (root / "preferred-folder" / "CONFIGURED_FOLDER_MARKER").mkdir(parents=True)
    (root / "preferences-result.txt").write_text("LIVE_RESULT_FIRST\nLIVE_RESULT_LAST\n")
    with (root / "config.toml").open("a") as config_file:
        config_file.write('thinking_display = "folded"\ntool_output_display = "expanded"\ncompletion_scroll = "preserve"\ndesktop_notifications = false\n')
        config_file.write('default_working_directory = %s\n[models."test/viewport"]\ntemperature = 0.0\nreasoning_effort = "high"\n' % json.dumps(str(root / "preferred-folder")))
(root / "sessions").mkdir()
fixture = root / "sessions" / "viewport_fixture.jsonl"
entries = [{"type": "session", "version": 1, "id": "viewport_fixture", "timestamp": "2026-09-07T00:00:00Z",
            "cwd": str(root), "title": "Viewport fixture", "model": "test/viewport"}]


def entry(identifier, parent, message):
    entries.append({"type": "message", "id": identifier, "parentId": parent, "timestamp": "2026-09-07T00:00:00Z", "message": message})


entry("user", "", {"role": "user", "text": "Synthetic original prompt"})
entry("call", "user", {"role": "assistant", "toolCalls": [{"id": "fixture-call", "name": "bash", "arguments": {"command": "printf " + "a" * 130 + "TARGET"}}]})
entry("result", "call", {"role": "toolResult", "toolCallId": "fixture-call", "text": "synthetic result"})
entry("answer", "result", {"role": "assistant", "text": "Original visible answer"})
if preferences_mode:
    entries[-1]["rawResponse"] = {"reasoning": "CONFIG_SAVED_THOUGHT"}
    entries[-2]["message"]["text"] = "SAVED_RESULT_FIRST\nSAVED_RESULT_LAST"
if branch_mode:
    parent = "answer"
    for i in range(40):
        entry("branch%d" % i, parent, {"role": "user" if i % 2 == 0 and i != 14 else "assistant",
            "text": " \n\t\nVisible branch %d\nSecond paragraph" % i})
        parent = "branch%d" % i
        if i == 21:
            entries[-1]["rawResponse"] = {"partial": True}
            entries.append({"type": "custom_message", "id": "canceled-partial", "parentId": parent,
                "customType": "turn_outcome", "targetId": parent,
                "content": "[turn interrupted by user — received output is partial]", "display": True})
            parent = "canceled-partial"
        if i == 25:
            entries.append({"type": "custom_message", "id": "canceled-empty", "parentId": parent,
                "customType": "turn_outcome", "targetId": "canceled-empty",
                "content": "[turn interrupted by user — no output received]", "display": True})
            parent = "canceled-empty"
    entries.append({"type": "label", "id": "branch-label", "parentId": parent,
        "targetId": "branch20", "label": " \nNamed turn\nHidden label line"})
if maintenance_mode:
    entries.append({"type": "reasoning_change", "id": "pin", "parentId": "answer", "effort": "high"})
    parent = "pin"
    for i in range(100):
        entry("u%d" % i, parent, {"role": "user", "text": "Earlier question %d" % i})
        entry("a%d" % i, "u%d" % i, {"role": "assistant", "text": "Earlier answer %d" % i})
        parent = "a%d" % i
fixture.write_text("".join(json.dumps(e) + "\n" for e in entries))
if scroll_queue_mode:
    (root / "queue-image.png").write_bytes(base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a5XcAAAAASUVORK5CYII="))
if audit_mode:
    for i in range(25):
        (root / ("folder%02d" % i)).mkdir()
(root / "bin").mkdir()
for name, action in [("wl-copy", 'urllib.request.urlopen(url, data=sys.stdin.buffer.read()).read()'),
                     ("wl-paste", 'sys.stdout.buffer.write(urllib.request.urlopen(url).read())')]:
    path = root / "bin" / name
    path.write_text("#!%s\nimport sys, urllib.request\nurl = %r\n%s\n" % (sys.executable, url + "/clipboard", action))
    path.chmod(0o700)

pid, fd = pty.fork()
if pid == 0:
    os.environ.pop("OPENROUTER_API_KEY", None)
    os.environ.pop("NO_COLOR", None)
    os.environ.update(ARKEN_HOME=str(root), TERM="xterm-256color", COLORTERM="truecolor",
                      WAYLAND_DISPLAY="synthetic-clipboard", PATH=str(root / "bin") + ":" + os.environ["PATH"])
    if audit_mode:
        os.environ["TMPDIR"] = str(root)
    os.chdir(root)
    os.execv(binary, [binary])

class TerminalScreen(pyte.Screen):
    # Bubble Tea uses VT scroll-region commands. pyte does not implement CSI
    # S/T, so implement their standard semantics instead of treating the
    # resulting stale rows as an application rendering defect.
    def back_tab(self, count=1):
        # CSI Z moves back by tab stops. Ignoring it leaves old digits
        # on screen when the branch picker updates only a row's number.
        for _ in range(count or 1):
            self.cursor.x = max((x for x in self.tabstops if x < self.cursor.x), default=0)

    def scroll_up(self, count=1):
        x, y = self.cursor.x, self.cursor.y
        self.cursor.y = self.margins.bottom if self.margins else self.lines - 1
        for _ in range(count or 1):
            self.index()
        self.cursor.x, self.cursor.y = x, y

    def scroll_down(self, count=1):
        x, y = self.cursor.x, self.cursor.y
        self.cursor.y = self.margins.top if self.margins else 0
        for _ in range(count or 1):
            self.reverse_index()
        self.cursor.x, self.cursor.y = x, y


class TerminalStream(pyte.Stream):
    csi = dict(pyte.Stream.csi, S="scroll_up", T="scroll_down", Z="back_tab")


screen = TerminalScreen(100, 30)
# Let the emulator answer DSR at the actual cursor, not a guessed home cell.
screen.write_process_input = lambda data: os.write(fd, data.encode())
stream = TerminalStream(screen)
decode = codecs.getincrementaldecoder("utf-8")("replace")
trace = (root / "terminal.ansi").open("wb")


def resize(width, height):
    screen.resize(lines=height, columns=width)
    # pyte keeps old tab stops, so a tab can jump beyond the right edge.
    screen.tabstops = set(range(8, width, 8))
    # pyte leaves its cursor outside the screen on shrink; real terminals clamp.
    screen.cursor.x = min(screen.cursor.x, width - 1)
    screen.cursor.y = min(screen.cursor.y, height - 1)
    for row in list(screen.buffer):
        if row >= height:
            del screen.buffer[row]
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", height, width, 0, 0))
    os.kill(pid, signal.SIGWINCH)


def pump(duration=0.15):
    deadline = time.monotonic() + duration
    while time.monotonic() < deadline:
        ready, _, _ = select.select([fd], [], [], max(0, deadline - time.monotonic()))
        if not ready:
            break
        try:
            data = os.read(fd, 65536)
        except OSError:
            break
        if not data:
            break
        trace.write(data)
        stream.feed(decode.decode(data))


def send(data):
    os.write(fd, data)
    pump()


def view():
    return "\n".join(line.rstrip() for line in screen.display)


def await_text(text, timeout=10):
    deadline = time.monotonic() + timeout
    while text not in view() and time.monotonic() < deadline:
        pump(0.1)
    assert text in view(), "missing %r\n%s" % (text, view())


def report(label):
    print("PASS:", label, flush=True)


def hover(text):
    footer = screen.display[-1]
    col = footer.index(text)
    send(("\x1b[<35;%d;%dM" % (col + 1, screen.lines)).encode())
    return col


def click(col):
    send(("\x1b[<0;%d;%dM\x1b[<0;%d;%dm" % (col + 1, screen.lines, col + 1, screen.lines)).encode())


def blue_hint(text):
    await_text(text)
    start = screen.display[-1].index(text)
    for col in range(start, start + len(text)):
        assert screen.buffer[screen.lines - 1][col].fg == "8b93b8", view()


def check_footer():
    def check_live_spend():
        footer = screen.display[-1]
        assert footer.rstrip().endswith("$0.02") and footer.count("$") == 1, view()
        assert screen.buffer[screen.lines - 1][footer.index("$")].fg == "57514a", view()

    await_text("Original visible answer")
    send(b"\t")  # Allow tools in this isolated fixture.
    send(b"start background job\r")
    await_text("Allow once")
    check_live_spend()
    report("only the dim session total updates during tool approval")
    send(b"\x1b[B\r")
    await_text("BACKGROUND_STARTED")
    check_live_spend()
    (root / "live-spend.txt").write_text(view())
    release_job_reply.set()
    await_text("$0.05 · $0.05")
    await_text("&1")
    footer = screen.display[-1]
    assert "background job running" not in view() and ":jobs" not in footer, view()
    start = footer.index("&1")
    for x in (start, start + 1):
        cell = screen.buffer[screen.lines - 1][x]
        assert cell.fg == "7dcfff" and not cell.bold, cell
    assert hover("&1") == start
    blue_hint(":jobs")
    assert screen.display[-1].index("&1") == start, view()
    col = footer.index("$0.05")
    assert screen.buffer[screen.lines-1][col].fg == "9ece6a", screen.buffer[screen.lines-1][col]

    def inspect_job(mouse=False):
        if mouse:
            click(screen.display[-1].index("&1") + 1)
        else:
            send(b":jobs\r")
        await_text("Jobs · 1 active")
        await_text("running")
        send(b"\r")
        await_text("JOB_ALIVE")
        assert "stopped" not in view(), view()
        send(b"\x1b")
        await_text("Jobs · 1 active")
        send(b"\x1b")
        await_text("&1")

    inspect_job(mouse=True)
    report("cyan &1 reveals :jobs on hover and opens the list and output on click")
    resize(40,18)
    pump(.3)
    send(b":jobs\r")
    await_text("A stop all")
    await_text("esc close")
    send(b"\x1b")
    for width, height in [(55,18), (80,24), (100,30)]:
        resize(width,height)
        pump(.3)
        await_text("&1")
        assert "$0.05 · $0.05" in screen.display[-1], view()
        col = hover("&1")
        blue_hint(":jobs")
        assert screen.display[-1].index("&1") == col, view()
        (root / ("footer-jobs-%dx%d.txt" % (width,height))).write_text(view())
    send(b"interrupt this turn\r")
    await_text("INTERRUPT_READY")
    assert "esc stop turn" not in view(), view()
    assert "· $0.05" not in screen.display[-1], view()
    inspect_job()
    send(b"\x1b")
    await_text("interrupted by user")
    await_text("$0.00 (incomplete) · $0.05")
    send(b"next turn\r")
    await_text("NEXT_TURN_RUNNING")
    assert "incomplete" not in screen.display[-1], view()
    send(b"queued turn\r")
    await_text("+1q · &1")
    hover("+1q")
    blue_hint("click to manage queue")
    resize(55, 18)
    pump(.3)
    send(b"\x1b[H")
    await_text("↓ · +1q · &1")
    arrow = screen.display[-1].index("↓")
    hover("&1")
    blue_hint(":jobs")
    click(arrow)
    assert "↓" not in screen.display[-1] and "+1q · &1" in screen.display[-1], view()
    resize(100, 30)
    pump(.3)
    inspect_job(mouse=True)
    send(b"\x1b[27;5;27~")  # Ctrl+Escape removes queued work.
    release_footer.set()
    await_text("$0.10 · $0.15")
    assert len(requests) == 4, len(requests)
    report("green turn cost appears at completion, sums calls, marks interruption, and clears on next start")
    (root / "job-finish").touch()
    deadline=time.monotonic()+5
    while "&1" in screen.display[-1] and time.monotonic()<deadline:
        pump(.1)
    assert "&1" not in screen.display[-1], view()
    send(b":jobs\r")
    await_text("Jobs · 0 active")
    await_text("completed")
    send(b"\r")
    await_text("JOB_FINISHED")
    send(b"\x1b")
    send(b"\x1b")
    send(b"\x13")
    pump(.3)
    send(b"\r")
    await_text("NEXT_TURN_FINISHED")
    assert "$0.15" in screen.display[-1] and "· $0.15" not in screen.display[-1], view()
    assert "incomplete" not in screen.display[-1], view()
    report("job hint disappears on natural completion; reopened session shows total alone")

    send(b"start review jobs\r")
    await_text("Allow once")
    send(b"\x1b[B\r")
    await_text("TIMEOUT_JOB")
    send(b"\x1b[B\r")
    await_text("REVIEW_JOBS_STARTED")
    await_text("&2")
    click(screen.display[-1].index("&2"))
    await_text("Jobs · 2 active")
    assert view().index("running · echo LONG_JOB") < view().index("completed · echo JOB_ALIVE"), view()
    send(b"A")
    await_text("Stop 2 background jobs?")
    send(b"\x1b")
    await_text("Jobs · 2 active")
    send(b"\r")
    await_text("job-")
    await_text("running · echo LONG_JOB")
    send(b"A")
    await_text("Stop 2 background jobs?")
    send(b"\x1b")
    await_text("job-")
    send(b"\x1b")
    send(b"\x1b")
    await_text("Background job timed out · echo TIMEOUT_JOB")
    assert "&1" in screen.display[-1], view()
    send(b":jobs all\r")
    await_text("Stop 1 background job?")
    send(b"\r")
    await_text("Jobs · 0 active")
    await_text("stopped · echo LONG_JOB")
    await_text("timed out · echo TIMEOUT_JOB")
    report("jobs render active first, publish timeouts, and confirm both bulk-stop routes")


def check_scroll_queue():
    await_text("Original visible answer")
    assert "↓" not in screen.display[-1], view()
    send(b"first response\r")
    await_text("SCROLL_RUNNING_1")
    assert "↓" not in screen.display[-1], view()
    send(b"\x1b[H")
    await_text("↓")

    arrow = hover("↓")
    blue_hint("End scroll to bottom")
    assert screen.buffer[screen.lines - 1][arrow].fg == "c3cbf1", view()
    assert "↓ · End scroll to bottom" in screen.display[-1], view()
    assert screen.display[-1].index("↓") == arrow, view()
    report("without a queue, hover help sits beside the arrow without moving it")
    send((":img " + str(root / "queue-image.png") + "\r").encode())
    send(b"second waiting original\r")
    await_text("Message queued · 1 waiting")
    await_text("+1q")
    send(b"third waiting message\r")
    await_text("Message queued · 2 waiting")
    await_text("+2q")
    pump(4.2)
    assert "Message queued" not in view(), view()
    assert "queued:" not in view(), view()
    assert "+2q" in screen.display[-1], view()
    report("queue confirmation expires while the amber +2q footer count remains")

    for width, height in [(55, 18), (80, 24), (100, 30)]:
        resize(width, height)
        pump(.3)
        await_text("+2q")
        col = screen.display[-1].index("+2q")
        assert screen.buffer[screen.lines - 1][col].fg == "e0af68", view()
        assert len(screen.display) == height, view()
        (root / ("scroll-queue-%dx%d.txt" % (width, height))).write_text(view())
    arrow = hover("↓")
    blue_hint("End scroll to bottom")
    queue_col = hover("+2q")
    blue_hint("click to manage queue")
    assert screen.display[-1].index("↓") == arrow, view()
    assert screen.display[-1].index("+2q") == queue_col, view()
    click(arrow)
    assert "↓" not in screen.display[-1], view()
    assert screen.display[-1].index("+2q") == queue_col, view()
    report("hover help is notice blue, targets stay fixed, and clicking the arrow returns to bottom")

    send(b"preserved unsent draft")
    click(queue_col)
    await_text("Queue · 2 waiting")
    await_text("1 image attached")
    assert "preserved unsent draft" not in view(), view()
    for width, height in [(55, 18), (80, 24), (100, 30)]:
        resize(width, height)
        pump(.3)
        await_text("Queue · 2 waiting")
        await_text("enter edit")
        assert "delete cancel" in view(), view()
        assert "second waiting" in view() and "third waiting" in view(), view()
        (root / ("queue-popup-%dx%d.txt" % (width, height))).write_text(view())
    send(b"s")
    await_text("after tools")
    send(b"s")
    pump(.2)
    assert " · after tools" not in view(), view()
    send(b"s")
    await_text("after tools")
    send(b"\r")
    await_text("Edit queued message")
    send(b"\x01\x0babandoned edit")
    send(b"\x1b")
    await_text("Queue · 2 waiting")
    await_text("second waiting original")
    send(b"\r")
    await_text("Edit queued message")
    edited = "EDITED café 日本語\nsecond line"
    send(b"\x01\x0b")
    clipboard.append(edited.replace("\n", "\r\n").encode())
    send(b"\x16")
    await_text("EDITED café 日本語")
    await_text("second line")
    clipboard.append(b"partial" + b"\n" * 10000)
    send(b"\x16")
    await_text("10,000 lines")
    assert "partial" not in view(), view()
    release_scroll_queue[1].set()
    deadline = time.monotonic() + 5
    while "SCROLL_DONE_1" not in fixture.read_text() and time.monotonic() < deadline:
        pump(.1)
    assert "SCROLL_DONE_1" in fixture.read_text()
    pump(.3)
    assert len(requests) == 1, "message started while it was being edited"
    assert "Edit queued message" in view(), view()
    send(b"\r")
    deadline = time.monotonic() + 5
    while len(requests) < 2 and time.monotonic() < deadline:
        pump(.1)
    assert len(requests) == 2, requests
    await_text("Queue · 1 waiting")
    await_text("third waiting message")
    records = [json.loads(line) for line in fixture.read_text().splitlines()]
    saved = next(e["message"] for e in records if e.get("message", {}).get("text") == edited)
    assert len(saved.get("images", [])) == 1, saved
    send(b"\x1b[3~")  # Delete cancels the selected waiting message.
    await_text("No queued messages.")
    send(b"\x1b")
    await_text("preserved unsent draft")
    assert "+1q" not in screen.display[-1], view()
    release_scroll_queue[2].set()
    await_text("SCROLL_DONE_2")
    assert "↓" not in screen.display[-1], view()
    assert len(requests) == 2, requests
    report("centered queue popup edits exact multiline text, preserves attachments and draft, and cancels the selected item")

    send(b"\x1b[H")
    await_text("↓")
    send(b"\x1b[F")
    assert "↓" not in screen.display[-1], view()
    send(b"\x1b[5~")
    await_text("↓")
    for _ in range(80):
        send(b"\x1b[<65;3;3M")
        if "↓" not in screen.display[-1]:
            break
    assert "↓" not in screen.display[-1], view()
    send(b"\x05" + b"\x7f" * len("preserved unsent draft") + b":queue\r")
    await_text("No queued messages.")
    send(b"\x1b")
    report("idle scroll hint appears above the bottom and clears on End or scrolling down")


def check_preferences():
    await_text("Original visible answer")
    await_text("SAVED_RESULT_LAST")
    assert "CONFIG_SAVED_THOUGHT" not in view(), view()
    await_text("thinking…")

    def arrow(row):
        for suffix in ("M", "m"):
            send(("\x1b[<0;3;%d%s" % (row + 1, suffix)).encode())

    row = next(i for i, line in enumerate(screen.display) if "thinking…" in line)
    arrow(row)
    await_text("CONFIG_SAVED_THOUGHT")
    arrow(row)
    assert "CONFIG_SAVED_THOUGHT" not in view()
    row = next(i for i, line in enumerate(screen.display) if "✓ bash" in line)
    arrow(row)
    assert "SAVED_RESULT_LAST" not in view()
    arrow(row)
    await_text("SAVED_RESULT_LAST")
    report("configured saved folding, expanded result tails, and manual arrow overrides")

    send(b"preferences request\r")
    await_text("PREFERENCE_PARAGRAPH_39")
    assert preferences_output.is_set()
    send(b"\x1b[H")
    # Expanded arguments add real rows. Reveal the live result rather than
    # assuming both saved and live tool blocks fit above the fold.
    def reveal_live_result():
        for _ in range(10):
            if "LIVE_RESULT_LAST" in view():
                break
            send(b"\x1b[<65;10;10M")
        await_text("LIVE_RESULT_LAST")

    reveal_live_result()
    assert "CONFIG_LIVE_THOUGHT" not in view(), view()
    for width in (55, 100):
        resize(width, 30)
        pump(0.4)
        reveal_live_result()
    before = screen.display[1].strip()
    release_preferences.set()
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        if "PREFERENCES_COMPLETE" in fixture.read_text():
            break
        pump(0.1)
    assert "PREFERENCES_COMPLETE" in fixture.read_text()
    pump(0.5)
    assert screen.display[1].strip() == before, "completion moved the reading anchor"
    assert "PREFERENCES_COMPLETE" not in view(), view()
    assert all(req["temperature"] == 0 and req.get("reasoning", {}).get("effort") == "high" for req in requests), requests
    report("live folded thinking, full tool output, resize, preserved completion scroll, and model preferences on the wire")
    send(b"\x1b[F")
    await_text("PREFERENCES_COMPLETE")
    send(b":reason\r")
    send(b"\x1b[H")
    assert "thinking…" not in view(), view()
    report("manual visibility override and End still work")


def check_hints():
    send(b":imgs\r")
    await_text("(no pending images)")
    pump(1.5)
    send(b":imgs\r")
    pump(2.7)
    assert "(no pending images)" in view(), "older timer cleared replacement hint"
    pump(1.6)
    assert "(no pending images)" not in view(), view()
    assert "[auto]" in screen.display[-1], view()
    report("confirmation expires while idle; old timer cannot erase same-text replacement")

    send(b":imgs\r")
    await_text("(no pending images)")
    send(b"\x1b[5~")  # Page Up, without typing anything.
    assert "(no pending images)" not in view(), view()
    report("reading/navigation clears confirmation without editing the prompt")

    send(b":label\r")
    await_text("label this branch point:")
    pump(4.4)
    assert "label this branch point:" in view(), view()
    send(b"\x1b")
    send(b":open missing-hint-fixture\r")
    await_text("no session missing-hint-fixture")
    pump(4.4)
    assert "no session missing-hint-fixture" in view(), view()
    send(b"\x1b")
    report("active input instructions and errors remain untimed")

    send(b"\tpermission audit\r")
    await_text("WAITING_FOR_PICKER")
    release_permission.set()
    await_text("Permission")
    pump(4.4)
    assert "Permission" in view() and len(requests) == 1, view()
    send(b"\x1b")
    await_text("AUDIT_COMPLETE")
    result = next(m for m in requests[-1]["messages"] if m.get("tool_call_id") == "audit-deny")
    assert result["content"] == "error: the user did not allow this bash call", result
    report("permission remains pending beyond hint lifetime and Escape denies it")
    (root / "hints-final-screen.txt").write_text(view())


def check_tui_audit():
    def paste(value):
        send(b"\x1b[200~" + value.encode() + b"\x1b[201~")

    compacted = [dict(entries[0], id="compacted_identity", title="")]
    compacted.extend([
        {"type": "message", "id": "first", "message": {"role": "user", "text": "Original identity"}},
        {"type": "label", "id": "label", "parentId": "first", "targetId": "first", "label": "Stable branch label"},
        {"type": "message", "id": "kept", "parentId": "label", "message": {"role": "user", "text": "Recent question"}},
        {"type": "compaction", "id": "compact", "parentId": "kept", "firstKeptEntryId": "kept", "summary": "Synthetic summary"},
    ])
    (root / "sessions" / "compacted_identity.jsonl").write_text("".join(json.dumps(e) + "\n" for e in compacted))

    for width, height in [(100, 30), (80, 24), (55, 18)]:
        resize(width, height)
        pump(0.2)
        send(b":")
        await_text("Commands")
        await_text("esc close")
        send(b"\x1b[A")  # Wrap directly to the final command.
        await_text("› :quit")
        await_text("esc close")
        (root / ("commands-%dx%d.txt" % (width, height))).write_text(view())
        send(b"\x1b")
        send(b"\x15")
    report("command menu keeps its last selection and controls visible at three sizes")

    send(b"keep navigation draft")
    send(b"\x13")
    paste("Viewport fixture")
    await_text(":Viewport fixture")
    await_text("Viewport fixture")
    send(b"\x1b")
    await_text("keep navigation draft")
    send(b"\x13")
    paste("Stable branch label")
    await_text("› Stable branch label")
    send(b"\x1b")
    await_text("keep navigation draft")
    report("resume list retains and finds branch labels after compaction")
    send(b"\x0e")
    send(b"\x1b[B" * 20)
    paste("folder03")
    await_text(":folder03")
    await_text("› here")
    send(b"\x1b[B\r")
    await_text("/folder03")
    send(b"\x1b")
    await_text("keep navigation draft")
    send(b"\x1b")
    report("resume and folder paste filter correctly; canceled navigation preserves draft")

    send(b"\x06")
    paste("long folder/" * 20 + "tail.png")
    await_text("tail.png▌")
    assert "[auto]" in screen.display[-1], view()
    send(b"\x1b")
    report("long attachment input keeps its editing end visible and footer on the last row")

    clipboard.append("Text paste with café".encode())
    send(b"\x16")  # Ctrl+V reads text without opening image attachment.
    await_text("› Text paste with café")
    assert "image name:" not in view(), view()
    send(b"\x1b")
    report("Ctrl+V pastes clipboard text into the editor")

    send(b"preserve my draft")
    for value in ["ordinary clipboard prose", "line of clipboard prose\n" * 50, "long clipboard prose " * 400]:
        clipboard.append(value.encode())
        send(b"\x1b[118;6u")
        await_text("no image in clipboard")
        assert "clipboard prose" not in view() and "image name:" not in view(), view()
        assert "› preserve my draft" in view() and "Original visible answer" in view(), view()
        send(b"\x1b[D")  # Dismiss the notice so the next check requires a fresh one.
    send(b"\x1b")
    report("image shortcut with text keeps draft and transcript intact without echoing clipboard contents")

    # A minimal valid PNG through the fake clipboard utilities only.
    clipboard.append(base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l9sAAAAASUVORK5CYII="))
    send(b"\x1b[118;6u")  # Ctrl+Shift+V in the Kitty keyboard protocol.
    await_text("image name:")
    send(b"\x7f" * 64)
    paste("audit-diagram.png")
    await_text("image name: audit-diagram.png")
    send(b"\r")
    await_text("audit-diagram.png (clipboard)")
    staged = root / "audit-diagram.png"
    pixels = staged.read_bytes()
    send(b"\x1b")
    assert not staged.exists(), "clearing the draft leaked a staged screenshot"
    report("pasted image name is accepted and the staging file is cleared with the draft")
    original = root / "user-image.png"
    original.write_bytes(pixels)
    clipboard.append(str(original).encode())
    send(b"\x1b[118;6u")
    await_text("attached image from clipboard")
    await_text("user-image.png (clipboard)")
    send(b"\x1b")
    assert original.read_bytes() == pixels, "clearing the draft changed a user image"
    report("a copied image path still attaches and clearing it preserves the original")

    send(b"history first\r")
    await_text("AUDIT_COMPLETE")
    send(b"unsent audit draft")
    send(b"\x1b[B")
    await_text("› unsent audit draft")
    send(b"\x1b[A")
    await_text("› history first")
    send(b"\x1b[B")
    await_text("› unsent audit draft")
    send(b"\x1b")
    report("Down and a complete history round trip preserve the unsent draft")

    resize(80, 24)
    pump(0.2)
    send(b"\t")  # Build mode in the disposable fixture; permission is denied.
    send(b"permission audit\r")
    await_text("WAITING_FOR_PICKER")
    send(b"@")
    await_text("Reference")
    release_permission.set()
    await_text("Permission")
    assert "Reference" not in view(), view()
    paste("must not edit hidden filter")
    assert "must not edit" not in view(), view()
    for width, height in [(85, 50), (55, 18), (80, 24)]:
        resize(width, height)
        pump(0.2)
        send(b"\x1b[F")  # End of a command wider and taller than the pane.
        await_text("COMMAND_END")
        assert all(t in view() for t in ("╭", "╮", "╰", "╯", "Permission", "› Deny", "Allow once", "PgUp/PgDn")), view()
        assert "$0.00" in screen.display[-1], view()
    (root / "permission-over-reference.txt").write_text(view())
    send(b"\x1b")
    await_text("Reference")
    assert "must not edit" not in view(), view()
    send(b"\x1b")
    await_text("AUDIT_COMPLETE")
    assert len(requests) == 3, len(requests)
    tool_result = next(m for m in requests[-1]["messages"] if m.get("tool_call_id") == "audit-deny")
    assert tool_result["content"] == "error: the user did not allow this bash call", tool_result
    report("permission visibly interrupts file picker, blocks hidden paste, and Escape denies")

    def paste_clipboard(value):
        clipboard.append(value.encode())
        send(b"\x16")

    for paste_text in (paste, paste_clipboard):
        long_prompt = "LONG_PASTE_START\n" + "café 日本語 and more text\n" * 280 + "tab\tand replacement �\nLONG_PASTE_END"
        paste_text(long_prompt.replace("\n", "\r\n"))
        await_text("LONG_PASTE_END")
        assert "LONG_PASTE_START" not in view(), view()
        assert sum(row.lstrip().startswith("› ") for row in screen.display) == 6, view()
        y = next(i for i, row in enumerate(screen.display) if "› [...]" in row)
        (root / "prompt-preview.txt").write_text(view())
        x = screen.display[y].index("[...]") + 2
        send(("\x1b[<0;%d;%dM\x1b[<0;%d;%dm" % (x+1, y+1, x+1, y+1)).encode())
        await_text("Edit prompt")
        await_text("LONG_PASTE_START")
        (root / "edit-prompt.txt").write_text(view())
        send(b"\x1b[B")
        paste("revised ")
        await_text("revised café")
        if paste_text is paste:
            send(b"\r")
            long_prompt = long_prompt.replace("\ncafé", "\nrevised café", 1)
        else:
            send(b"\x1b")
        await_text("› [...]")
        # A literal replacement character is valid UTF-8 both in a paste
        # and when typed. Check both against the actual provider payload.
        send(b"\x1b[1;5F")  # Ctrl+End
        send("typed �!".encode())
        await_text("LONG_PASTE_ENDtyped �!")
        long_prompt += "typed �!"
        request_number = len(requests) + 1
        send(b"\r")
        await_text(f"PASTE_RECEIVED_{request_number}")
        user_text = next(m["content"] for m in reversed(requests[-1]["messages"]) if m["role"] == "user")
        assert user_text == long_prompt, (len(user_text), len(long_prompt))
    report("long CRLF pastes, clickable preview, apply and discard preserve exact provider text")


def check_maintenance():
    def records():
        return [json.loads(line) for line in fixture.read_text().splitlines()]

    def leaf():
        history = records()
        markers = [e for e in history if e["type"] == "leaf"]
        return markers[-1].get("targetId", "") if markers else [e for e in history if e["type"] != "provider_usage"][-1]["id"]

    def await_requests(count):
        deadline = time.monotonic() + 10
        while len(requests) < count and time.monotonic() < deadline:
            pump(0.1)
        assert len(requests) == count, (count, len(requests), view())

    await_text("Earlier answer 99")
    await_text("[high]")
    old_leaf = leaf()
    send(b":compact\r")
    await_requests(1)
    send(b"\x1b")
    await_text("compaction canceled")
    assert leaf() == old_leaf
    assert not any(e["type"] == "compaction" for e in records())
    report("Escape cancels live manual compaction without moving the branch")

    send(b":compact\r")
    await_requests(2)
    send(b"queued maintenance prompt\r")
    await_text("+1q")
    release_summary.set()
    await_text("QUEUED_COMPLETE")
    await_text("[high]")
    assert len(requests) == 3, "redundant compaction or duplicate queue promotion"
    assert sum(e["type"] == "compaction" for e in records()) == 1
    assert sum(m.get("content") == "queued maintenance prompt" for m in requests[2]["messages"]) == 1
    report("compaction promotes queued prompt once and preserves the earlier effort pin")

    old_leaf = leaf()
    send(b":branch\r")
    await_text("message ")
    (root / "branch-picker-screen.txt").write_text(view())
    for width, height in [(100, 30), (80, 24), (55, 18)]:
        resize(width, height)
        send(b"\x1b[A" * len(records()))
        # The fixture's tool-only assistant step is now a navigable target.
        send(b"\x1b[B" * 41)
        await_text("› query  Earlier question 19")
        current = view()
        assert "› query  Earlier question 19" in current, current
        assert "summary [off]" in current, current
        assert "esc close" in current, current
        report("long branch picker keeps selection and controls visible at %dx%d" % (width, height))
    (root / "branch-picker-scrolled-screen.txt").write_text(view())
    send(b"\x1b[A" * len(records()))
    await_text("› query  Synthetic original prompt")
    send(b"s\r")
    await_requests(4)
    send(b"\x1b")
    await_text("jump canceled")
    assert leaf() == old_leaf
    assert not any(e["type"] == "branch_summary" for e in records())
    await_text("QUEUED_COMPLETE")
    report("Escape closes canceled branch summarization and retains the original conversation")
    send(b"\x13")
    pump(0.3)
    send(b"\r")
    await_text("QUEUED_COMPLETE")
    await_text("[high]")
    assert len(requests) == 4
    (root / "maintenance-screen.txt").write_text(view())
    report("reopening retains compacted history and effort without another provider request")


def check_branch_picker():
    await_text("Visible branch 39")
    send(b":branch\r")
    await_text("› reply  Visible branch 39")
    # Inspect actual terminal cells, including selected roles and cancellation.
    def expect_style(token, color, *, selected=False, bold=False, italics=False, strikethrough=False):
        row = next(i for i, line in enumerate(screen.display)
            if token in line and (not selected or "› " in line))
        col = screen.display[row].index(token)
        assert all(screen.buffer[row][x].fg == color and screen.buffer[row][x].bold == bold
            and screen.buffer[row][x].italics == italics
            and screen.buffer[row][x].strikethrough == strikethrough
            for x in range(col, col + len(token))), view()
        if selected:
            start = screen.display[row].index("› ")
            assert all(cell.bg != "343b48" for cell in screen.buffer[row].values()), view()
            query_col = next(line.index("Branch") for line in screen.display if "Branch" in line) + 2
            role_col = start + 2
            assert role_col == query_col + (0 if "query  " in screen.display[row] else 4), view()

    expect_style("reply", "ff85c8", selected=True)
    expect_style("Visible branch 39", "aaa294", selected=True)
    expect_style("›", "7aa2f7", selected=True, bold=True)
    expect_style("query", "fff44f", bold=True)
    expect_style("enter", "aaa294")
    expect_style("jump", "6f695f")
    expect_style("summary [off]", "8b93b8")
    send(b"s")
    await_text("summary [on]")
    expect_style("summary [on]", "e0af68")
    send(b"s")
    await_text("summary [off]")
    send(b"\x1b[A" * 200)
    await_text("› query  Synthetic original prompt")
    expect_style("query", "fff44f", selected=True, bold=True)
    expect_style("Synthetic original prompt", "dcdfe7", selected=True, bold=True)
    expect_style("tool", "8b93b8", italics=True)
    send(b"\x1b[B")
    await_text("› tool   bash printf")
    expect_style("tool", "8b93b8", selected=True, italics=True)
    expect_style("bash printf", "8b93b8", selected=True)
    # Three consecutive replies: retain the first label, then join their
    # previews without shifting the content column or selection arrow.
    send(b"\x1b[B" * 16)
    await_text("› ├─     Visible branch 14")
    expect_style("├─", "ff85c8", selected=True)
    expect_style("Visible branch 14", "aaa294", selected=True)
    group = [next(line for line in screen.display if "Visible branch %d" % i in line)
        for i in (13, 14, 15)]
    assert "reply  Visible branch 13" in group[0], view()
    assert "└─     Visible branch 15" in group[2], view()
    assert len({line.index("Visible") for line in group}) == 1, view()
    send(b"\x1b[B")
    await_text("› └─     Visible branch 15")
    expect_style("└─", "ff85c8", selected=True)
    report("consecutive replies use aligned twigs and keep every row selectable")
    send(b"\x1b[B" * 200)
    await_text("› reply  Visible branch 39")
    expect_style("reply", "ff85c8", selected=True)
    report("role colors, tool italics and four-space indentation survive selection without a background wash")
    send(b"\x1b[A" * 20)
    for width, height in [(100, 30), (80, 24), (55, 18), (55, 14)]:
        resize(width, height)
        pump(0.3)
        await_text("› query  Named turn — Visible branch 20")
        expect_style("query", "fff44f", selected=True, bold=True)
        expect_style("Named turn", "dcdfe7", selected=True, bold=True)
        assert "Hidden label line" not in view(), view()
        assert "summary [off]" in view(), view()
        summary_row = next(i for i, line in enumerate(screen.display) if "summary [off]" in line)
        summary_col = screen.display[summary_row].index("summary [off]")
        assert abs(summary_col + len("summary [off]") / 2 - width / 2) <= 1, view()
        for i in (summary_row - 1, summary_row + 1):
            gap = screen.display[i].strip()
            assert gap.startswith("│") and gap.endswith("│") and gap[1:-1].isspace(), view()
        assert "message 24 of 44" in view(), view()
        assert "earlier" not in view() and "later" not in view() and "×" not in view() and "•" not in view(), view()
        assert "esc close" in view(), view()
        (root / ("branch-%dx%d.txt" % (width, height))).write_text(view())
        report("blank-leading messages and multiline labels stay visible at %dx%d" % (width, height))
    send(b"\r")
    await_text("(jumped)")
    history = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert [e for e in history if e["type"] == "leaf"][-1]["targetId"] == "branch19"
    send(b":branch\r")
    await_text("› reply  Visible branch 19")
    send(b"\x1b[B")
    await_text("› query  Named turn — Visible branch 20")
    send(b"\x1b[B")
    await_text("› reply  Visible branch 21")
    expect_style("Visible branch 21", "57514a", selected=True)
    expect_style("reply", "57514a", selected=True, strikethrough=True)
    expect_style("›", "7aa2f7", selected=True, bold=True)
    send(b"\r")
    await_text("(jumped)")
    history = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert [e for e in history if e["type"] == "leaf"][-1]["targetId"] == "branch20"
    send(b":branch\r")
    await_text("› query  Named turn — Visible branch 20")
    send(b"\x1b[B" * 6)
    await_text("› reply  (canceled before output)")
    expect_style("(canceled before output)", "57514a", selected=True)
    expect_style("reply", "57514a", selected=True, strikethrough=True)
    expect_style("›", "7aa2f7", selected=True, bold=True)
    send(b"\r")
    await_text("(jumped)")
    history = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert [e for e in history if e["type"] == "leaf"][-1]["targetId"] == "branch25"
    send(b":branch\r")
    await_text("› reply  Visible branch 25")
    send(b"\x1b[B")
    await_text("› reply  (canceled before output)")
    send(b"\x1b")
    report("Enter branches before queries and exact canceled replies, including no-output replies; parked targets remain reachable")
    resize(100, 30)
    pump(0.3)
    backup = fixture.with_suffix(".bak")
    fixture.rename(backup)
    try:
        send(b":branch\r")
        await_text("could not load branch history")
        assert "no past turns" not in view(), view()
    finally:
        backup.rename(fixture)
    assert not requests, "branch picker unexpectedly called the provider"
    report("unreadable history reports an error; no provider requests made")



def check_recovery():
    await_text("Original visible answer")
    send(b"retry before output\r")
    await_text("Provider unavailable · retry 1/2")
    await_text("retry 2/2 in 2s")
    await_text("retry 2/2 in 1s")
    await_text("Reconnecting · 2/2 · esc cancel")
    assert "✓ Reconnected" not in view(), view()
    assert "retry 2/2 in" not in view(), view()
    release_recovery_output[3].set()
    await_text("RECONNECTED_BEFORE_OUTPUT")
    await_text("✓ Reconnected")
    assert "Reconnecting" not in view() and "continuing reply" not in view(), view()
    assert not release_recovery_done[3].is_set()
    (root / "recovery-resumed-text-screen.txt").write_text(view())
    release_recovery_done[3].set()
    await_text("cache 0.0%")
    report("early retries without usage preserve the provider's explicit zero cache hits")
    assert "✓ Reconnected" in view(), view()
    report("countdown and reconnect spinner give way to confirmation on text, surviving completion")
    assert len(requests) == 3, len(requests)
    assert requests[0] == requests[1] == requests[2], "empty-output retry changed payload"
    report("two reconnects retain identical model, session and request payload")

    send(b"\t")
    send(b"retry partial reply\r")
    await_text("EXECUTED_ONCE")
    send(b"\x1b[B\r")  # Allow once in the synthetic fixture.
    await_text("RECOVERY_PARTIAL")
    await_text("Connection interrupted · retry 1/2")
    await_text("Reconnecting · 1/2")
    assert "✓ Reconnected" not in view(), view()
    release_recovery_output[6].set()
    await_text("RECOVERY_REASONING_RESUMED")
    await_text("✓ Reconnected · continuing reply")
    (root / "recovery-resumed-reasoning-screen.txt").write_text(view())
    release_recovery_done[6].set()
    await_text("RECOVERY_FINISHED")
    await_text("cache partly unreported")
    assert len(requests) == 6, len(requests)
    assert (root / "recovery-tool.txt").read_text() == "EXECUTED_ONCE"
    wire = json.dumps(requests[5])
    assert "RECOVERY_PARTIAL" in wire and "EXECUTED_ONCE" in wire
    assert "Arken connection recovery" in wire
    assert "unfinished synthetic reasoning" not in wire
    (root / "recovery-screen.txt").write_text(view())
    report("mid-reply disconnect preserves partial text and recorded tool result; shell runs once")
    report("interrupted generation without usage leaves the turn cache figure incomplete")

    send(b"exhaust reconnects\r")
    await_text("retry 2/2")
    await_text("turn failed")
    pump(.3)
    assert len(requests) == 9, len(requests)
    assert "automatic retries exhausted" in view(), view()
    assert "Reconnecting" not in view() and "✓ Reconnected" not in view() and "retry 2/2 in" not in view(), view()
    send(b"cancel reconnect wait\r")
    await_text("retry 1/2 in 30s")
    send(b"\r")
    await_text("retry 1/2 in 29s")
    send(b"temporary queued prompt\r")
    await_text("Message queued")
    await_text("Provider unavailable · retry 1/2 in")
    assert len(requests) == 10 and "30s" not in view(), view()
    send(b"\x1b[27;5;27~")
    await_text("dropped the next queued message")
    report("empty Enter and queue feedback preserve the active countdown")
    send(b"\x1b")
    await_text("interrupted by user")
    pump(1.2)
    assert len(requests) == 10, "cancellation reconnected"
    assert "retry 1/2 in" not in view() and "Reconnecting" not in view() and "✓ Reconnected" not in view(), view()
    send(b"permanent provider failure\r")
    await_text("Synthetic provider recovery advice.")
    assert "synthetic refusal" in view(), view()
    assert "Reconnecting" not in view() and "✓ Reconnected" not in view(), view()
    assert len(requests) == 11, len(requests)
    (root / "recovery-failure-advice-screen.txt").write_text(view())
    report("permanent failure retains multiline provider advice in the visible outcome")
    resize(55, 18)
    pump(.3)
    send(b"rate limit\r")
    await_text("Rate limited · retry 1/2 in 2s · esc cancel")
    await_text("✓ Request accepted")
    assert len(requests) == 13 and "Reconnected" not in view(), view()
    pump(4.3)
    assert "✓ Request accepted" not in view(), view()
    report("rate limit and immediate success fit at 55 columns, confirmation expires while idle")
    records = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert sum(e.get("message", {}).get("toolCallId") == "recovery-once" for e in records) == 1
    assert sum(e.get("customType") == "provider_recovery" for e in records) == 1
    assert sum(e.get("customType") == "turn_outcome" for e in records) == 3
    (root / "recovery-requests.json").write_text(json.dumps(requests, indent=2))
    report("retry exhaustion stops after two attempts; Escape cancels advertised backoff")


try:
    print("Launcher:", binary, "->", os.path.realpath(binary), "\nFixture:", root, flush=True)
    resize(100, 30)
    pump(1)
    if preferences_mode:
        send(b"n\r")
        await_text("CONFIGURED_FOLDER_MARKER")
        report("configured initial working directory")
        send(b"\x1b")
    send(b"r\r")
    pump(0.3)
    send(b"\r")
    if footer_mode:
        check_footer()
        raise SystemExit(0)
    if scroll_queue_mode:
        check_scroll_queue()
        raise SystemExit(0)
    if preferences_mode:
        check_preferences()
        raise SystemExit(0)
    if recovery_mode:
        check_recovery()
        raise SystemExit(0)
    if branch_mode:
        check_branch_picker()
        raise SystemExit(0)
    if hints_mode:
        await_text("Original visible answer")
        check_hints()
        raise SystemExit(0)
    if audit_mode:
        await_text("Original visible answer")
        check_tui_audit()
        raise SystemExit(0)
    if maintenance_mode:
        check_maintenance()
        raise SystemExit(0)
    await_text("Original visible answer")
    report("installed launcher resumes isolated fixture")
    send(b":search TARGET\r")
    await_text("TARGET")
    await_text("Original visible answer")
    send(b"\x1b")
    send(b"\x1b[F")
    await_text("Original visible answer")
    report("long tool wraps; search exit and End retain left-aligned conversation")

    row = next(i for i, line in enumerate(screen.display) if "Original visible" in line)
    col = screen.display[row].index("Original")
    for code, x, suffix in [(0, col + 1, "M"), (32, col + 9, "M"), (0, col + 9, "m")]:
        send(("\x1b[<%d;%d;%d%s" % (code, x, row + 1, suffix)).encode())
    await_text("ctrl+c copy")
    send(b"\x03")
    await_text("copied to clipboard")
    assert clipboard[-1] == b"Original", clipboard
    assert "ctrl+c copy" not in view()
    report("native mouse drag copies exact text through isolated clipboard")

    draft = "Draft café 日本語\nsecond line"
    send(b"\x1b[200~" + draft.encode() + b"\x1b[201~")
    send(b"\x03")
    await_text("prompt copied to clipboard")
    assert clipboard[-1] == draft.encode(), clipboard
    assert "second line" in view(), view()
    # Clear both lines through the editor, without sending the draft.
    send(b"\x01\x0b\x08\x01\x0b")
    report("Ctrl+C copies the exact multiline input draft and leaves it editable")

    send(b"first request\r")
    await_text("Synthetic answer paragraph")
    send(b"second queued\r")
    await_text("+1q")
    send(b"\x1b")
    await_text("QUEUED_COMPLETE")
    await_text("interrupted by user")
    assert len(requests) == 2
    second = json.dumps(requests[1])
    assert "CANCEL_PARTIAL_VISIBLE" in second and "interrupted by user" in second
    assert sum(m.get("role") == "user" and m.get("content") == "second queued" for m in requests[1]["messages"]) == 1
    report("cancel preserves partial and marker; queue promotes once with retained context")
    send(b"\x13")
    pump(0.3)
    send(b"\r")
    await_text("QUEUED_COMPLETE")
    await_text("interrupted by user")
    report("reopening preserves interrupted turn")

    for width, height in [(55, 18), (80, 24), (100, 30)]:
        resize(width, height)
        pump(0.4)
        await_text("QUEUED_COMPLETE")
        assert sum("$0.00" in row for row in screen.display) == 1, view()
        assert "incomplete" not in screen.display[-1], view()
        # The narrow footer sheds effort before the spend counter.
        if width >= 80:
            assert sum("[auto]" in row for row in screen.display) == 1, view()
        (root / ("screen-%dx%d.txt" % (width, height))).write_text(view())
        report("resize %dx%d retains latest answer and one footer" % (width, height))

    send(b"thinking stress\r")
    deadline = time.monotonic() + 10
    while not large_reasoning_sent.is_set() and time.monotonic() < deadline:
        pump(0.02)
    assert large_reasoning_sent.is_set(), "provider did not send large reasoning"
    started = time.monotonic()
    send(b"draft while thinking")
    await_text("draft while thinking", timeout=2)
    report("input remains responsive during large thinking render (%.2fs)" % (time.monotonic() - started))
    await_text("REASON_TAIL", timeout=15)
    send(b"\x0b")  # Ctrl+K hides reasoning while it continues to arrive.
    await_text("reasoning hidden")
    send(b"\x0b")
    await_text("REASON_TAIL", timeout=15)
    for width, height in [(55, 18), (100, 30), (100, 35)]:
        resize(width, height)
        await_text("draft while thinking")
    await_text("REASON_TAIL", timeout=15)
    send(b"\x1b")
    await_text("interrupted by user", timeout=15)
    records = [json.loads(line) for line in fixture.read_text().splitlines()]
    reason = next(e["rawResponse"]["reasoning"] for e in records if "REASON_BEGIN" in e.get("rawResponse", {}).get("reasoning", ""))
    assert reason.count("Let me think about step ") == 18550 and "REASON_END" in reason
    status = Path("/proc/%d/status" % pid).read_text()
    peak_kib = int(next(line.split()[1] for line in status.splitlines() if line.startswith("VmHWM:")))
    assert peak_kib < 512 * 1024, "large thinking used %.1f MiB RSS" % (peak_kib / 1024)
    report("large thinking folds, resizes and cancels with all paragraphs saved; peak RSS %.1f MiB" % (peak_kib / 1024))
    send(b"\x1b")  # Clear the preserved draft after canceling the turn.
    resize(100, 30)

    send(b"large response\r")
    await_text("LARGE_TAIL")
    send(b"typed while rendering")
    await_text("typed while rendering")
    send(b"\x1b")
    await_text("interrupted by user")
    assert not any("tail tail" in row for row in screen.display), view()
    assert sum("[auto]" in row for row in screen.display) == 1, view()
    records = [json.loads(line) for line in fixture.read_text().splitlines()]
    assert any("LARGE_BEGIN" in e.get("message", {}).get("text", "") and "LARGE_TAIL" in e.get("message", {}).get("text", "") for e in records)
    report("large live Markdown displays, accepts input, and survives cancellation")
    (root / "final-screen.txt").write_text(view())
    print("FINAL SCREEN:\n" + view(), flush=True)
    # Clear the unsent editor text, then quit during another live response.
    send(b"\x1b")
    send(b"quit during response\r")
    deadline = time.monotonic() + 10
    while len(requests) < 5 and time.monotonic() < deadline:
        pump(0.1)
    assert len(requests) == 5
    pump(0.6)
    send(b"not executed on exit\r")
    await_text("+1q")
    send(b"\x11")
    deadline = time.monotonic() + 10
    exited = False
    while time.monotonic() < deadline:
        pump(0.1)
        done, status = os.waitpid(pid, os.WNOHANG)
        if done:
            assert os.waitstatus_to_exitcode(status) == 0, status
            exited = True
            break
    assert exited, "normal exit did not settle"
    records = [json.loads(line) for line in fixture.read_text().splitlines()]
    history = [e for e in records if e["type"] != "leaf"]
    assert history[-1].get("customType") == "turn_outcome"
    assert "LARGE_BEGIN" in history[-2].get("message", {}).get("text", "")
    assert len(requests) == 5, "exit promoted queued work"
    report("normal quit saves partial output and does not execute queued prompts")
finally:
    finished.set()
    try:
        os.write(fd, b"\x11")
        pump(0.1)
        done, _ = os.waitpid(pid, os.WNOHANG)
        if not done:
            os.kill(pid, signal.SIGTERM)
            os.waitpid(pid, 0)
    except (OSError, ChildProcessError):
        pass
    os.close(fd)
    trace.close()
    server.shutdown()
    server.server_close()

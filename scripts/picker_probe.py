"""Installed picker checks with disposable sessions and a local catalogue only.
Run: uv run --offline --isolated --with pyte scripts/picker_probe.py
"""
import argparse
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
import subprocess
import tempfile
import termios
import threading
import time

import pyte


parser = argparse.ArgumentParser()
parser.add_argument("--xdg", action="store_true", help="exercise XDG storage instead of portable ARKEN_HOME")
args = parser.parse_args()

binary = shutil.which("arken")
assert binary
root = Path(tempfile.mkdtemp(prefix="arken-picker-probe-"))
config_root = root / "config" / "arken" if args.xdg else root
data_root = root / "data" / "arken" if args.xdg else root
config_root.mkdir(parents=True, exist_ok=True)
data_root.mkdir(parents=True, exist_ok=True)
work = root / "work"
work.mkdir()
for name in ["alpha", "beta", "gamma"]:
    (work / name).mkdir()
for name in ["joke file.md", "line\nbreak.md", "café notes.md"]:
    (work / name).write_text("Synthetic file.\n")
for i in range(25):
    (work / ("file%02d.md" % i)).write_text("Synthetic file.\n")
posts = []
export_dir = work / "synthetic-protected-export"
export_dir.mkdir()


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        models = [{"id": "test/model%02d" % i, "name": "Model %02d" % i,
                   "context_length": 200000, "pricing": {"prompt": "0", "completion": "0"},
                   "supported_parameters": ["reasoning"],
                   "reasoning": {"supported_efforts": ["high", "medium", "low"],
                                 "default_enabled": True}} for i in range(25)]
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"data": models}).encode())

    def do_POST(self):
        posts.append(self.path)
        self.send_error(400, "Picker checks must not submit prompts")


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Provider)
threading.Thread(target=server.serve_forever, daemon=True).start()
(config_root / "config.toml").write_text(
    'api_key = "synthetic-only"\ndefault_model = "test/model00"\n'
    'base_url = "http://127.0.0.1:%d"\n' % server.server_port
    + 'protected_paths = ["%s"]\n' % export_dir)
(data_root / "sessions").mkdir()
for i in range(25):
    entries = [{"type": "session", "version": 1, "id": "fixture%02d" % i,
                "timestamp": "2026-09-22T12:%02d:00Z" % i, "cwd": str(work),
                "title": "Session %02d" % i, "model": "test/model%02d" % (0 if i == 24 else i)},
               {"type": "message", "id": "u", "message": {"role": "user", "text": "Synthetic original prompt"}},
               {"type": "message", "id": "a", "parentId": "u",
                "message": {"role": "assistant", "text": "FIXTURE_READY"}},
               {"type": "label", "id": "label", "parentId": "a", "targetId": "a", "label": "Old branch label"},
               {"type": "compaction", "id": "compact", "parentId": "label",
                "firstKeptEntryId": "u", "summary": "SYNTHETIC_COMPACTION_MARKER"}]
    (data_root / "sessions" / ("fixture%02d.jsonl" % i)).write_text(
        "".join(json.dumps(e) + "\n" for e in entries))
env = dict(os.environ, ARKEN_HOME=str(root), TERM="xterm-256color", COLORTERM="truecolor")
env.pop("OPENROUTER_API_KEY", None)
if args.xdg:
    env.pop("ARKEN_HOME", None)
    env.update(XDG_CONFIG_HOME=str(root / "config"), XDG_DATA_HOME=str(root / "data"),
               XDG_CACHE_HOME=str(root / "cache"), XDG_CONFIG_DIRS=str(root / "system-config"))
    # A misleading launch-directory config must not affect XDG startup.
    (work / "config.toml").write_text("invalid legacy config must be ignored")


class Screen(pyte.Screen):
    # Bubble Tea emits CSI S/T, which pyte otherwise ignores.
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


class Stream(pyte.Stream):
    csi = dict(pyte.Stream.csi, S="scroll_up", T="scroll_down")


pid, fd = pty.fork()
if pid == 0:
    os.chdir(work)
    os.execve(binary, [binary], env)
screen = Screen(100, 30)
screen.write_process_input = lambda data: os.write(fd, data.encode())
stream = Stream(screen)
decode = codecs.getincrementaldecoder("utf-8")("replace")


def pump(duration=0.18):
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
        stream.feed(decode.decode(data))


def send(data):
    os.write(fd, data.encode() if isinstance(data, str) else data)
    pump()


def view():
    return "\n".join(line.rstrip() for line in screen.display)


def expect(text):
    deadline = time.monotonic() + 8
    while text not in view() and time.monotonic() < deadline:
        pump()
    assert text in view(), "missing %r\n%s" % (text, view())


def resize(width, height):
    screen.resize(lines=height, columns=width)
    # pyte keeps old tab stops, so a tab can jump beyond the right edge.
    screen.tabstops = set(range(8, width, 8))
    screen.cursor.x = min(screen.cursor.x, width - 1)
    screen.cursor.y = min(screen.cursor.y, height - 1)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", height, width, 0, 0))
    os.kill(pid, signal.SIGWINCH)
    pump()


def report(label):
    print("PASS:", label, flush=True)


try:
    resize(100, 30)
    expect("resume")
    # Dense entry artwork must be completely erased on the sparse New screen.
    # The large size used to retain logo cells beside the selected directory.
    for width, height in [(100, 30), (160, 50), (80, 24), (55, 18)]:
        resize(width, height)
        expect("resume")
        assert any(c in view() for c in "█▓▒░"), view()
        send("n\r")
        expect("Directory")
        assert not any(c in view() for c in "█▓▒░"), view()
        (root / ("new-%dx%d.txt" % (width, height))).write_text(view())
        send("\x1b")
        expect("resume")
    report("entry to New clears the logo at large, normal and narrow sizes")
    resize(100, 30)
    send("r\r")
    expect("Session 24")
    assert "Old branch label" not in view(), view()
    for _ in range(24):
        send(b"\x1b[B")
    expect("› Session 00")
    for _ in range(24):
        send(b"\x1b[A")
    expect("› Session 24")
    send(b"\x1b[200~ Session 24 \x1b[201~")
    expect("› Session 24")
    send("\r")
    expect("FIXTURE_READY")
    send(":title Renamed by command\r")
    send(":resume\r")
    expect("Renamed by command")
    assert "Old branch label" not in view(), view()
    for size in [(80, 24), (55, 18), (100, 30)]:
        resize(*size)
        expect("Renamed by command")
    send(b"\x1b")
    send(":resume\r")
    expect("Renamed by command")
    send("Renamed\r")
    expect("FIXTURE_READY")
    report("resume scroll/filter/resize and command rename after reopening")

    send("keep draft ")
    send("@")
    expect("Reference")
    send("joke file")
    expect("@joke file")
    expect("› joke file.md")
    send("\r")
    expect('keep draft "joke file.md"')
    send("@")
    expect("Reference")
    send(b"\x1b[200~" + ("日本語" * 40 + "tail").encode() + b"\x1b[201~")
    for size in [(80, 24), (55, 18), (100, 30)]:
        resize(*size)
        expect("tail")
        expect("esc close")
    send(b"\x1b")
    expect('keep draft "joke file.md"')
    send("@line")
    expect(r"line\nbreak.md")
    assert "› line\nbreak.md" not in view()
    send(b"\x1b")
    report("@ spaces, quoted insertion, long pasted query, unusual filename, resize and cancel")

    send(b"\x0e")  # Ctrl+N: preserve the existing draft while checking New.
    expect("Directory")
    send("gamma")
    send(b"\x1b[B")
    expect("› gamma")
    send(b"\x1b")
    expect("› gamma")
    send("\r")
    expect("/gamma")
    send(b"\x1b[D")
    send("\r")
    expect("Model")
    expect("model00")
    recent_order = ["model00", "model23", "model22", "model21", "model20", "model01"]
    positions = [view().index(name) for name in recent_order]
    assert positions == sorted(positions), view()
    assert view().count("model23") == 1, view()
    report("New picker shows five distinct recent models before the alphabetic catalogue")
    send(b"\x1b[200~model24\x1b[201~")
    expect("› model24")
    send(b"\x1b")
    expect("Directory")
    send(b"\x1b")
    expect('keep draft "joke file.md"')
    send(b"\x15")  # Clear draft only in the disposable fixture.
    report("directory filter clear preserves selection; New model filter and cancel preserve draft")

    for command, title in [(":model", "Model"), (":effort", "Effort"),
                           (":branch", "Branch")]:
        send(command + "\r")
        expect(title)
        send(b"\x1b[B")
        for size in [(55, 18), (80, 24), (100, 30)]:
            resize(*size)
            expect(title)
        send(b"\x1b")
        expect("FIXTURE_READY")
    report("model, effort and branch pickers navigate, resize and cancel")
    # Commands share the prompt: filter, browse, paste arguments, and dismiss.
    for width, height in [(100, 30), (80, 24), (55, 18)]:
        resize(width, height)
        send(":")
        expect("Commands")
        expect("› :queue")
        expect("FIXTURE_READY")
        send(b"\x1b[A")
        expect("› :quit")
        expect("esc close")
        (root / ("commands-%dx%d.txt" % (width, height))).write_text(view())
        # Save terminal cells for visual inspection without real session data.
        cells = [[dict(char=screen.buffer[y][x].data, fg=screen.buffer[y][x].fg,
                       bg=screen.buffer[y][x].bg, bold=screen.buffer[y][x].bold)
                  for x in range(width)] for y in range(height)]
        (root / ("commands-%dx%d.json" % (width, height))).write_text(json.dumps(cells))
        send(b"\x1b")
        assert "Commands" not in view(), view()
        expect("› :")
        send(b"\x15")
    send(":")
    send(b"\x1b[<65;4;10M")  # SGR mouse wheel down selects the next command.
    expect("› :jobs")
    send(b"\x1b[<65;4;10M")
    expect("› :discuss")
    send(b"\x1b[<64;4;10M")
    expect("› :jobs")
    send(b"\x15")
    send(":re")
    expect("› :resume")
    expect(":reason")
    send(b"\x1b[B")
    expect("› :reason")
    send(b"\x1b[A")
    expect("› :resume")
    send("\r")
    expect("Renamed by command")
    send(b"\x1b")
    expect("FIXTURE_READY")
    expect("[discuss]")
    send(":discuss\r")
    assert "[discuss]" not in view(), view()
    send(":discuss\r")
    expect("[discuss]")
    send(b"\t")
    assert "[discuss]" not in view(), view()
    send(b"\t")
    expect("[discuss]")
    assert not posts, posts
    report(":discuss and Tab toggle the installed mode and footer without a model request")
    send(":q")
    expect("› :quit (:q)")
    send(b"\x1b[B")
    expect("› :queue")
    send(b"\x1b")
    expect("› :q")
    send(b"\x15")
    send(":")
    send(b"\x1b[200~title Command popup title\x1b[201~")
    expect(":title <name>")
    assert "Commands" not in view(), view()
    send("\r")
    send(":tit")
    expect("› :title <name>")
    send("\r")
    expect("rename to:")
    expect("Command popup title")
    send(b"\x1b")
    send(":zzzzz")
    expect("No matching commands")
    send("\r")
    expect("No matching commands")
    send(b"\x15")
    send(":")
    send(b"\x7f")
    assert "Commands" not in view(), view()
    send(":title @literal")
    assert "Reference" not in view(), view()
    expect("› :title @literal")
    send(b"\x15")
    send("ordinary: text")
    assert "Commands" not in view(), view()
    send(b"\x15")
    report("live commands filter, select, preserve drafts, accept pasted arguments, and fit three sizes")
    target = export_dir / "chosen.md"
    send(":export " + str(target) + "\r")
    expect("exported active branch to")
    exported = target.read_text()
    assert "Synthetic original prompt" in exported and "FIXTURE_READY" in exported
    assert exported.count("### Compacted context\n\n> SYNTHETIC_COMPACTION_MARKER") == 1
    assert exported.index("FIXTURE_READY") < exported.index("### Compacted context")
    assert target.stat().st_mode & 0o777 == 0o600
    send(":export " + str(target) + "\r")
    expect("refused to overwrite")
    assert target.read_text() == exported
    report("export includes compaction and originals, permits user-chosen protected destination and refuses overwrite")
    assert not posts, posts
    send(":q")
    send(b"\x1b")
    assert "Commands" not in view(), view()
    send("\r")
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        done, status = os.waitpid(pid, os.WNOHANG)
        if done:
            pid = None
            assert os.waitstatus_to_exitcode(status) == 0
            break
        pump(0.1)
    assert pid is None, "exact :q did not quit after dismissing suggestions"
    report(":q quits with the command popup dismissed")

    # Exercise the installed piped command, then restart the actual TUI picker.
    result = subprocess.run([binary, "-last"], input=":title Renamed from REPL\n:q\n",
                            text=True, capture_output=True, env=env, cwd=work, timeout=15)
    assert result.returncode == 0 and 'renamed to "Renamed from REPL"' in result.stdout, result.stdout + result.stderr
    os.close(fd)
    pid, fd = pty.fork()
    if pid == 0:
        os.chdir(work)
        os.execve(binary, [binary], env)
    screen.reset()
    decode.reset()
    resize(100, 30)
    expect("resume")
    send("r\r")
    expect("Renamed from REPL")
    assert "Old branch label" not in view(), view()
    send("Renamed from REPL\r")
    expect("FIXTURE_READY")
    assert not posts, posts
    report("piped :title persists into a fresh TUI resume picker; zero model requests")
finally:
    (root / "last-screen.txt").write_text(view())
    if pid is not None:
        os.kill(pid, signal.SIGTERM)
        os.waitpid(pid, 0)
    os.close(fd)
    server.shutdown()
    print("Synthetic evidence:", root, flush=True)

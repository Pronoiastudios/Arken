"""Installed Arken web-tool round trip with synthetic HTTP pages and provider.
Run: uv run --offline --isolated --with pyte scripts/web_probe.py
Exercises the ordinary TUI permission dialog; no real provider or search calls.
"""
import argparse
import codecs
import fcntl
import http.server
import json
import os
from pathlib import Path
import pty
import re
import select
import shutil
import signal
import struct
import tempfile
import termios
import threading
import time
import pyte

parser = argparse.ArgumentParser()
parser.add_argument("--approval-wait", type=float, default=0, help="Seconds to leave the fetch permission dialog open")
parser.add_argument("--pdf-worker-fault", choices=["cancel", "deadline", "crash"], help="Stop or kill the first PDF worker; verify saved-file recovery and a successful retry")
parser.add_argument("--xdg", action="store_true", help="verify PDF storage under XDG_CACHE_HOME")
args = parser.parse_args()
assert 0 <= args.approval_wait <= 55
binary = shutil.which("arken")
assert binary, "arken launcher not found"
root = Path(tempfile.mkdtemp(prefix="arken-web-probe-"))
config_root = root / "config" / "arken" if args.xdg else root
data_root = root / "data" / "arken" if args.xdg else root
pdf_cache = root / "cache" / "arken" / "web" if args.xdg else root / "webcache"
config_root.mkdir(parents=True, exist_ok=True)
data_root.mkdir(parents=True, exist_ok=True)
requests, failures, search_hits, page_hits = [], [], [], []

def make_pdf():
    stream = "BT /F1 12 Tf 72 720 Td (PDF_CONTENT_VERIFIED) Tj ET"
    if args.pdf_worker_fault:
        # Valid comments keep the worker busy receiving the fixture long enough
        # to observe and stop it. No hostile PDF or production fault hook needed.
        stream += "\n%" + " " * (16 << 20) + "\n"
    objects = ["<< /Type /Catalog /Pages 2 0 R >>",
               "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
               "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
               "<< /Length %d >>\nstream\n%s\nendstream" % (len(stream), stream),
               "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"]
    body = "%PDF-1.4\n"
    offsets = []
    for n, obj in enumerate(objects, 1):
        offsets.append(len(body))
        body += "%d 0 obj\n%s\nendobj\n" % (n, obj)
    xref = len(body)
    body += "xref\n0 6\n0000000000 65535 f \n"
    body += "".join("%010d 00000 n \n" % n for n in offsets)
    body += "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n" % xref
    return body.encode("ascii")


class Provider(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_): pass
    def do_GET(self):
        self.send_response(200)
        if self.path == "/paper.pdf":
            self.send_header("Content-Type", "application/pdf")
            self.end_headers()
            self.wfile.write(make_pdf())
        elif self.path.startswith("/page"):
            page_hits.append(self.path)
            self.send_header("Content-Type", "text/html; charset=utf-8")
            self.end_headers()
            self.wfile.write(('<html><head><base href="/docs/"><meta name="citation_title" content="Synthetic paper"><meta name="citation_author" content="Alice"><meta name="citation_doi" content="10.1234/synthetic"><meta name="citation_pdf_url" content="/paper.pdf"></head><main><p>FETCH_PREFIX café 日本語 ' + 'long paragraph ' * 300 + '</p><a href="next">More</a></main></html>').encode())
        else:
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            if self.path.startswith("/search?"):
                search_hits.append(self.path)
                body = {"results": [] if "time_range=" in self.path else [{"title":"Synthetic page", "url":url+"/page", "content":"Synthetic result.", "authors":["Alice"], "doi":"10.1234/synthetic", "pdf_url":url+"/paper.pdf"}]}
            else:
                body = {"data":[{"id":"test/web", "name":"Web test", "context_length":200000, "pricing":{"prompt":"0","completion":"0"}, "supported_parameters":[]}]}
            self.wfile.write(json.dumps(body).encode())
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        requests.append(body)
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        try:
            n = len(requests)
            messages = body["messages"]
            if n == 1:
                tool_args = {"query":"synthetic web probe", "time_range":"month"}
            elif n == 2:
                result = next(m["content"] for m in reversed(messages) if m["role"] == "tool")
                assert "-r1] Synthetic page" in result and "showing unfiltered results" in result, result
                assert "Authors: Alice" in result and "DOI: https://doi.org/10.1234/synthetic" in result and "-r1.pdf]" in result, result
                assert len(search_hits) == 2 and len(page_hits) == 0
                tool_args = {"fetch_ref":re.search(r"\[(s[a-z0-9]+-r1)\]", result)[1], "max_chars":1024}
            elif n == 3:
                result = next(m["content"] for m in reversed(messages) if m["role"] == "tool")
                assert result.startswith("FETCH_PREFIX café 日本語"), result
                assert "[page truncated at 1024 characters" in result and url+"/docs/next" in result, result
                assert "Title: Synthetic paper" in result and "PDF: "+url+"/paper.pdf" in result, result
                tool_args = {"query":"synthetic web probe", "time_range":"month"}
            elif n == 4:
                result = next(m["content"] for m in reversed(messages) if m["role"] == "tool")
                assert "showing unfiltered results" in result and len(search_hits) == 2 and len(page_hits) == 1
                assert "-r1.pdf]" in result, result
                search = next(m["content"] for m in reversed(messages) if m["role"] == "tool" and "showing unfiltered results" in m["content"])
                tool_args = {"fetch_ref":re.search(r"\[(s[a-z0-9]+-r1\.pdf)\]", search)[1]}
            elif args.pdf_worker_fault and n == 5:
                result = next(m["content"] for m in reversed(messages) if m["role"] == "tool")
                assert "PDF_CONTENT_VERIFIED" not in result, result
                if args.pdf_worker_fault == "cancel":
                    assert any(m.get("content") == "queued PDF recovery" for m in messages), messages
                    assert "interrupt" in result.lower() or "stopped" in result.lower() or "cancel" in result.lower(), result
                else:
                    assert "No PDF text was extracted" in result and "Saved PDF" in result, result
                    assert ("time limit" if args.pdf_worker_fault == "deadline" else "worker failed") in result, result
                self.delta({"content":"PDF_FAILURE_CONTAINED"}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                return
            elif args.pdf_worker_fault and n == 6:
                search = next(m["content"] for m in reversed(messages) if m["role"] == "tool" and "showing unfiltered results" in m["content"])
                tool_args = {"fetch_ref":re.search(r"\[(s[a-z0-9]+-r1\.pdf)\]", search)[1]}
            else:
                result = next(m["content"] for m in reversed(messages) if m["role"] == "tool")
                assert "PDF_CONTENT_VERIFIED" in result and "Original PDF saved to" in result, result
                assert result.startswith("[Extracted PDF text follows.") and "pdftotext" not in result, result
                assert len(list(pdf_cache.glob("*.pdf"))) == 1
                self.delta({"content":"WEB_PROBE_COMPLETE"}, "stop")
                self.wfile.write(b"data: [DONE]\n\n")
                return
            self.delta({"tool_calls":[{"index":0,"id":"web-%d"%n,"type":"function","function":{"name":"web","arguments":json.dumps(tool_args)}}]}, "tool_calls")
            self.wfile.write(b"data: [DONE]\n\n")
        except Exception as err:
            failures.append(repr(err))
            self.delta({"content":"WEB_PROBE_FAILED"}, "stop")
            self.wfile.write(b"data: [DONE]\n\n")
    def delta(self, delta, finish):
        self.wfile.write(("data: "+json.dumps({"choices":[{"delta":delta,"finish_reason":finish}]})+"\n\n").encode())
        self.wfile.flush()

server=http.server.ThreadingHTTPServer(("127.0.0.1",0),Provider)
server.daemon_threads=True
threading.Thread(target=server.serve_forever,daemon=True).start()
url="http://127.0.0.1:%d"%server.server_port
(config_root/"config.toml").write_text('api_key = "synthetic-only"\ndefault_model = "test/web"\nbase_url = "%s"\nsearxng_url = "%s"\nweb_fetch_private = true\nweb_fetch_timeout_seconds = 20\nweb_pdf_parse_timeout_seconds = %d\ncompact_at_tokens = 1000000\n' % (url,url,1 if args.pdf_worker_fault == "deadline" else 300))
(data_root/"sessions").mkdir()
fixture=data_root/"sessions"/"web_fixture.jsonl"
entries=[{"type":"session","version":1,"id":"web_fixture","timestamp":"2026-09-12T00:00:00Z","cwd":str(root),"title":"Web fixture","model":"test/web"},
{"type":"message","id":"u","timestamp":"2026-09-12T00:00:00Z","message":{"role":"user","text":"Synthetic fixture"}},
{"type":"message","id":"a","parentId":"u","timestamp":"2026-09-12T00:00:00Z","message":{"role":"assistant","text":"WEB_FIXTURE_READY"}}]
fixture.write_text("".join(json.dumps(e)+"\n" for e in entries))
pid,fd=pty.fork()
if pid==0:
    os.environ.update(ARKEN_HOME=str(root),TERM="xterm-256color",COLORTERM="truecolor")
    if args.xdg:
        os.environ.pop("ARKEN_HOME", None)
        os.environ.update(XDG_CONFIG_HOME=str(root / "config"), XDG_DATA_HOME=str(root / "data"),
                          XDG_CACHE_HOME=str(root / "cache"), XDG_CONFIG_DIRS=str(root / "system-config"))
    for name in ["OPENROUTER_API_KEY","SEARXNG_URL"]: os.environ.pop(name,None)
    os.chdir(root)
    os.execv(binary,[binary])
class TerminalScreen(pyte.Screen):
    # Bubble Tea uses VT scroll-region commands. pyte does not implement CSI
    # S/T, so implement their standard semantics instead of treating the
    # resulting stale rows as an application rendering defect.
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
    csi = dict(pyte.Stream.csi, S="scroll_up", T="scroll_down")


screen = TerminalScreen(100, 30)
# Let the emulator answer DSR at the actual cursor, not a guessed home cell.
screen.write_process_input = lambda data: os.write(fd, data.encode())
stream = TerminalStream(screen)
decode = codecs.getincrementaldecoder("utf-8")("replace")
trace = (root / "terminal.ansi").open("wb")


def resize(width, height):
    screen.resize(lines=height, columns=width)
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


worker_stopped = threading.Event()
stop_watching = threading.Event()
worker_pid = None


def process_children(parent):
    for task in Path("/proc/%d/task" % parent).glob("*"):
        try:
            yield from map(int, (task / "children").read_text().split())
        except OSError:
            continue


def stop_first_pdf_worker():
    global worker_pid
    while not stop_watching.is_set():
        # Walk only this synthetic Arken process's descendants. The parser
        # now runs beneath Bubblewrap and its PID-namespace reaper.
        children = list(process_children(pid))
        while children:
            child = children.pop()
            children.extend(process_children(child))
            try:
                command = Path("/proc/%d/cmdline" % child).read_bytes().split(b"\0")
                if command[:2] != [b"/arken-pdf-worker", b"--internal-pdf-worker"]:
                    continue
                os.kill(child, signal.SIGSTOP)
                worker_pid = child
                worker_stopped.set()
                return
            except OSError:
                continue
        time.sleep(.001)

watcher = None
if args.pdf_worker_fault:
    watcher = threading.Thread(target=stop_first_pdf_worker, daemon=True)
    watcher.start()


try:
    resize(100,30)
    pump(1)
    send(b"r\r")
    pump(.3)
    send(b"\r")
    await_text("WEB_FIXTURE_READY")
    send(b"verify web tools\r")
    await_text("Permission")
    await_text("Permission · Discuss mode")
    await_text("Allow web fetches for this session (both modes)")
    assert "fetch page: " + url + "/page" in view(), view()
    assert len(page_hits)==0, "fetch ran before approval"
    assert len(requests)==2 and len(search_hits)==2
    (root/"permission-screen.txt").write_text(view())
    pump(args.approval_wait)
    assert "Permission" in view(), "permission expired while waiting: " + view()
    assert len(page_hits)==0 and len(requests)==2, "waiting started or canceled the fetch"
    send(b"\x1b[B\r")
    deadline = time.monotonic() + 10
    while len(requests) < 4 and time.monotonic() < deadline: pump(.1)
    await_text("Permission")
    assert len(requests) == 4
    assert "fetch page: " + url + "/paper.pdf" in view(), view()
    send(b"\x1b[B\r")
    if args.pdf_worker_fault:
        deadline = time.monotonic() + 5
        while not worker_stopped.is_set() and time.monotonic() < deadline:
            pump(.01)
        assert worker_stopped.is_set(), "did not observe the parser worker"
        if args.pdf_worker_fault == "cancel":
            send(b"queued PDF recovery\r")
            await_text("+1q")
            send(b"\x1b")
        elif args.pdf_worker_fault == "crash":
            os.kill(worker_pid, signal.SIGKILL)
        await_text("PDF_FAILURE_CONTAINED", timeout=5)
        assert not Path("/proc/%d" % worker_pid).exists(), "worker was not reaped"
        saved = list(pdf_cache.glob("*.pdf"))
        assert len(saved) == 1 and saved[0].read_bytes() == make_pdf(), "original PDF changed"
        send(b"retry PDF extraction\r")
        await_text("Permission")
        send(b"\x1b[B\r")
    await_text("WEB_PROBE_COMPLETE")
    assert not failures, failures
    if args.xdg:
        assert not (root / "webcache").exists(), "PDF cache polluted working folder"
    assert len(requests)==(7 if args.pdf_worker_fault else 5)
    records=[json.loads(line) for line in fixture.read_text().splitlines()]
    results=[e["message"]["text"] for e in records if e.get("message",{}).get("role")=="toolResult"]
    assert len(results)==(5 if args.pdf_worker_fault else 4) and "FETCH_PREFIX café 日本語" in results[1]
    if args.pdf_worker_fault == "cancel":
        assert any("stopped during PDF fetch" in e.get("content", "") for e in records
                   if e.get("customType") == "turn_outcome"), "missing specific interruption marker"
    definitions=[]
    for request in requests:
        definitions_for_request=[t for t in request.get("tools",[]) if t["function"]["name"]=="web"]
        assert len(definitions_for_request)==1, "web definition missing or duplicated"
        definitions.append(definitions_for_request[0])
    assert all(d==definitions[0] for d in definitions), "web definition changed across tool steps"
    (root/"web-tool.json").write_text(json.dumps(definitions[0],indent=2,ensure_ascii=False))
    schema_bytes=len(json.dumps(definitions[0],separators=(",",":"),ensure_ascii=False).encode())
    (root/"final-screen.txt").write_text(view())
    print("PASS: installed launcher search -> permission -> fetch_ref -> cached search -> approved PDF reference; provider/session retain Unicode, citations, links, and fallback warning.")
    print("PASS: exactly one stable web tool definition per provider request; compact JSON is %d bytes (web-tool.json)." % schema_bytes)
    print("PASS: approval remained pending for %.1f seconds; fetch then completed." % args.approval_wait)
    if args.pdf_worker_fault:
        print("PASS: PDF worker %s contained; worker reaped, original PDF intact, retry extracted text%s." % (args.pdf_worker_fault, ", queued prompt promoted" if args.pdf_worker_fault == "cancel" else ""))
    print("Fixture:",root)
finally:
    stop_watching.set()
    if watcher:
        watcher.join(timeout=2)
    if worker_pid:
        try:
            os.kill(worker_pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    try:
        os.write(fd,b"\x11")
        deadline=time.monotonic()+5
        while time.monotonic()<deadline:
            pump(.1)
            done,status=os.waitpid(pid,os.WNOHANG)
            if done: break
        else:
            os.kill(pid,signal.SIGTERM)
            os.waitpid(pid,0)
    except (OSError,ChildProcessError): pass
    os.close(fd)
    trace.close()
    server.shutdown()
    server.server_close()
    if failures: print("Provider failures:",failures)

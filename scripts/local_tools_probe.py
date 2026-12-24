"""Installed local tools, permissions, @ and image checks. Synthetic local provider only.
Run: uv run --offline --isolated --with pyte scripts/local_tools_probe.py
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
import subprocess
import tempfile
import termios
import threading
import time
import pyte

from prompt_examples import documented_prompts

interactive_prompt,piped_prompt=documented_prompts()
binary=shutil.which("arken")
assert binary
root=Path(tempfile.mkdtemp(prefix="arken-local-tools-probe-"))
work=root/"work"
work.mkdir()
vault=root/"synthetic-vault"
vault.mkdir()
(vault/"secret").write_text("SYNTHETIC_PROTECTED")
(work/"joke file.md").write_text("\n\nbefore café\n")
(work/"alias.md").symlink_to(work/"joke file.md")
PNG="iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
(work/"image file.png").write_bytes(base64.b64decode(PNG))
# Fake clipboard commands ensure the real clipboard is never inspected.
bin_dir=root/"bin"
bin_dir.mkdir()
(bin_dir/"wl-copy").write_text("#!/bin/sh\nexit 0\n")
(bin_dir/"wl-paste").write_text('#!/bin/sh\ncase "$*" in *image/png*) exit 1;; esac\nprintf "%s" "$ARKEN_CLIPBOARD_FIXTURE"\n')
(bin_dir/"xclip").write_text("#!/bin/sh\nexit 1\n")
for p in bin_dir.iterdir():p.chmod(0o700)
requests,failures=[],[]
image_request_received=threading.Event()
image_reply_release=threading.Event()
# A helper can reopen the controlling terminal even with stdout and stderr piped.
tty_check="if (printf '%s%s' DIRECT_ TTY_WRITE >/dev/tty) 2>/dev/null; then echo tty_open; fi\n"
steps=[
 ("read",{"path":"joke file.md"}),
 ("glob",{"pattern":"**/**/[jk]*.md"}),
 ("grep",{"pattern":"before","include":"[jk]*.md"}),
 ("write",{"path":"denied.txt","content":"MUST_NOT_WRITE"}),
 ("write",{"path":"joke file.md","content":"before café","ensureFinalNewline":True}),
 ("edit",{"path":"alias.md","oldString":"before","newString":"after"}),
 ("edit",{"path":"joke file.md","oldString":"after","newString":"final"}),
 ("bash",{"command":tty_check+"printf 'shell start\n'\n"+"# detail café 日本語\n"*25+"printf shell_ok > shell.txt\ncat shell.txt # FINAL_COMMAND","timeout_seconds":1}),
 ("read",{"path":str(vault/"secret")}),
]
expected=["\n\nbefore café","joke file.md","joke file.md:3: before café","did not allow","final_newline=true","replaced 1","replaced 1","shell_ok","protected path"]
class Provider(http.server.BaseHTTPRequestHandler):
 def log_message(self,*_):pass
 def do_GET(self):
  self.send_response(200);self.send_header("Content-Type","application/json");self.end_headers()
  self.wfile.write(json.dumps({"data":[{"id":"test/local","name":"Local test","context_length":200000,"pricing":{"prompt":"0","completion":"0"},"supported_parameters":[],"architecture":{"input_modalities":["text","image"]}}]}).encode())
 def do_POST(self):
  body=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
  requests.append(body)
  self.send_response(200);self.send_header("Content-Type","text/event-stream");self.end_headers()
  try:
   systems=[m for m in body["messages"] if m["role"]=="system"]
   assert systems==[body["messages"][0]],"expected a single leading system message"
   system=systems[0]["content"]
   assert "You have vision" not in system,system
   n=len(requests)
   notes=[m["content"] for m in body["messages"] if m["role"]=="user" and str(m.get("content","")).startswith("[Arken: ")]
   if n<=16:
    assert system==interactive_prompt
    expected_modes=["[Arken: Discuss mode enabled.]","[Arken: Full tools enabled.]"]
    if n>=13:expected_modes.append("[Arken: Discuss mode enabled.]")
    if n>=15:expected_modes.append("[Arken: Full tools enabled.]")
    assert notes==expected_modes,notes
    assert body["tools"]==requests[0]["tools"]
    if n>1:
     previous=requests[-2]["messages"]
     assert body["messages"][:len(previous)]==previous,"earlier messages changed"
   else:
    assert system==piped_prompt
    assert not notes and not {t["function"]["name"] for t in body["tools"]}&{"bash","edit","write"}
   if n<=10:
    if n==1:
     user=next(m for m in reversed(body["messages"]) if m["role"]=="user")
     assert 'review "joke file.md"' in user["content"],user
    else:
     result=next(m["content"] for m in reversed(body["messages"]) if m["role"]=="tool")
     assert expected[n-2] in result,(n,result)
    if n<=len(steps):
     name,args=steps[n-1]
     self.delta({"tool_calls":[{"index":0,"id":"local-%d"%n,"type":"function","function":{"name":name,"arguments":json.dumps(args)}}]},"tool_calls")
    else:self.delta({"content":"LOCAL_TOOLS_COMPLETE"},"stop")
   elif n in (11,12):
    user=next(m for m in reversed(body["messages"]) if m["role"]=="user")
    images=[p for p in user["content"] if p["type"]=="image_url"]
    assert len(images)==1,(n,user)
    assert images[0]["image_url"]["url"]=="data:image/png;base64,"+PNG
    texts=[p.get("text","") for p in user["content"] if p["type"]=="text"]
    assert any("[attached image: image file.png]" in t for t in texts),(n,user)
    if n==11:
     image_request_received.set()
     assert image_reply_release.wait(20),"image probe did not release provider response"
    self.delta({"content":"IMAGE_COMPLETE_%d"%n},"stop")
   elif n==13:
    names=[t["function"]["name"] for t in body["tools"]]
    assert {"bash","write","edit"}<=set(names),names
    assert "vision" in names,names
    calls=[]
    for i,(name,args) in enumerate([
     ("vision",{"path":"image file.png"}),
     ("bash",{"command":"touch research-must-not-exist"}),
     ("edit",{"path":"joke file.md","oldString":"final","newString":"blocked"}),
     ("write",{"path":"after-tab.txt","content":"allowed"})]):
     calls.append({"index":i,"id":"research-"+name,"type":"function","function":{"name":name,"arguments":json.dumps(args)}})
    self.delta({"tool_calls":calls},"tool_calls")
   elif n==14:
    blocked=[m["content"] for m in body["messages"] if m.get("tool_call_id") in ("research-bash","research-edit","research-write")]
    assert len(blocked)==3 and all("blocked in discuss mode" in r for r in blocked),blocked
    companion=body["messages"][-1]
    assert companion["role"]=="user",companion
    assert any(p.get("image_url",{}).get("url")=="data:image/png;base64,"+PNG for p in companion["content"]),companion
    assert "research-vision" in companion["content"][0]["text"],companion
    self.delta({"content":"RESEARCH_COMPLETE"},"stop")
   elif n==15:
    assert body["messages"][-1]=={"role":"user","content":"go ahead"}
    self.delta({"tool_calls":[{"index":0,"id":"after-tab","type":"function","function":{"name":"write","arguments":json.dumps({"path":"after-tab.txt","content":"allowed"})}}]},"tool_calls")
   elif n==16:
    assert body["messages"][-1]["tool_call_id"]=="after-tab"
    assert "wrote 7 bytes" in body["messages"][-1]["content"]
    self.delta({"content":"FULL_TOOLS_COMPLETE"},"stop")
   elif n==17:
    calls=[]
    for i,(name,args) in enumerate([
     ("write",{"path":str(work/"piped-must-not-exist"),"content":"no"}),
     ("edit",{"path":str(work/"joke file.md"),"oldString":"final","newString":"no"}),
     ("bash",{"command":"touch "+str(work/"piped-must-not-exist")})]):
     calls.append({"index":i,"id":"piped-%d"%i,"type":"function","function":{"name":name,"arguments":json.dumps(args)}})
    self.delta({"tool_calls":calls},"tool_calls")
   else:
    results=[m["content"] for m in body["messages"] if m["role"]=="tool"]
    assert len(results)==3 and all("blocked in discuss mode" in r for r in results),results
    self.delta({"content":"PIPED_COMPLETE"},"stop")
   self.wfile.write(b"data: [DONE]\n\n")
  except Exception as err:
   failures.append(repr(err));self.delta({"content":"LOCAL_PROBE_FAILED"},"stop");self.wfile.write(b"data: [DONE]\n\n")
 def delta(self,delta,finish):
  self.wfile.write(("data: "+json.dumps({"choices":[{"delta":delta,"finish_reason":finish}]})+"\n\n").encode());self.wfile.flush()
server=http.server.ThreadingHTTPServer(("127.0.0.1",0),Provider)
server.daemon_threads=True
threading.Thread(target=server.serve_forever,daemon=True).start()
url="http://127.0.0.1:%d"%server.server_port
(root/"config.toml").write_text('api_key = "synthetic-only"\ndefault_model = "test/local"\nbase_url = "%s"\nprotected_paths = [%s]\ncompact_at_tokens = 1000000\n' % (url,json.dumps(str(vault))))
(root/"sessions").mkdir()
fixture=root/"sessions"/"local_fixture.jsonl"
entries=[{"type":"session","version":1,"id":"local_fixture","timestamp":"2026-09-13T00:00:00Z","cwd":str(work),"title":"Local tools fixture","model":"test/local"},
{"type":"message","id":"u","timestamp":"2026-09-13T00:00:00Z","message":{"role":"user","text":"Synthetic fixture"}},
{"type":"message","id":"a","parentId":"u","timestamp":"2026-09-13T00:00:00Z","message":{"role":"assistant","text":"LOCAL_FIXTURE_READY"}}]
fixture.write_text("".join(json.dumps(e)+"\n" for e in entries))
pid,fd=pty.fork()
if pid==0:
    os.environ.update(ARKEN_HOME=str(root),TERM="xterm-256color",COLORTERM="truecolor",PATH=str(bin_dir)+":"+os.environ["PATH"],WAYLAND_DISPLAY="synthetic-wayland",ARKEN_CLIPBOARD_FIXTURE=str(work/"image file.png"))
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



try:
 resize(100,30);pump(1);send(b"r\r");pump(.3);send(b"\r");await_text("LOCAL_FIXTURE_READY")
 # Legacy fixtures resume in discuss mode unless their chronological state is explicit.
 send(b"\t");pump(.2)
 send(b"review @")
 await_text("Reference")
 send(b"jk")
 send(b"\x7f\x7f")
 send(b"\x1b[200~joke\x1b[201~")
 send(b"\r")
 assert '"joke file.md"' in view(),view()
 send(b"\r")
 await_text("Permission")
 assert len(requests)==4,(len(requests),failures,view())
 await_text("overwrite if present")
 await_text("Allow Write for this session")
 assert not (work/"denied.txt").exists()
 # The assistant call is already saved and awaiting approval. A second
 # launcher must not repair it as an orphan, append a user turn, or move the leaf.
 env=os.environ.copy()
 env.update(ARKEN_HOME=str(root))
 for name in ("OPENROUTER_API_KEY","SEARXNG_URL"):env.pop(name,None)
 before=fixture.read_bytes()
 competing=subprocess.run([binary,"-last"],input="competing prompt\n:q\n",text=True,cwd=work,env=env,capture_output=True,timeout=10)
 assert "conversation is busy" in competing.stderr,competing
 assert fixture.read_bytes()==before,"competing launcher changed an open tool exchange"
 send(b"\r") # Deny is the default.
 await_text("overwrite if present")
 await_text("Final newline present")
 assert len(requests)==5
 send(b"\x1b[B\r") # Allow once.
 await_text("alias.md")
 await_text("Allow Edit for this session")
 assert len(requests)==6
 send(b"\x1b[B\x1b[B\r") # Remember edit for this session.
 deadline=time.monotonic()+10
 while len(requests)<8 and time.monotonic()<deadline:pump(.1)
 await_text("Permission")
 assert len(requests)==8,(len(requests),failures,view())
 assert (work/"alias.md").is_symlink()
 assert (work/"joke file.md").read_text()=="final café\n"
 for width,height in [(100,30),(80,24),(55,18)]:
  resize(width,height);pump(.3);send(b"\x1b[F")
  await_text("FINAL_COMMAND")
  assert "Allow once" in view() and "Enable YOLO for this session (all tools)" in view(),view()
  (root/("permission-%dx%d.txt"%(width,height))).write_text(view())
 pump(3) # Deliberately longer than the requested command deadline.
 assert not (work/"shell.txt").exists(),"shell started before approval"
 assert len(requests)==8
 resize(100,30);pump(.2);send(b"\x1b[B\r")
 await_text("LOCAL_TOOLS_COMPLETE")
 assert not failures,failures
 assert len(requests)==10
 assert (work/"shell.txt").read_text()=="shell_ok"
 trace.flush()
 assert b"DIRECT_TTY_WRITE" not in (root/"terminal.ansi").read_bytes(),f"bash wrote into the TUI in {root}"
 assert not (work/"denied.txt").exists()
 send(b':img "image file.png"\r')
 await_text('attached "image file.png"')
 send(b"verify image\r")
 await_text("1 image attached")
 assert image_request_received.wait(5),"provider did not receive image"
 (root/"image-during-response.txt").write_text(view())
 image_reply_release.set()
 await_text("IMAGE_COMPLETE_11")
 assert "1 image attached" in view(),"image indicator vanished after completion"
 send(b"\x1b[118;6u") # Ctrl+Shift+V attaches the image named by clipboard text.
 await_text("attached image from clipboard")
 send(b"verify clipboard image\r");await_text("IMAGE_COMPLETE_12")
 assert view().count("1 image attached")==2,view()
 send(b"\x13");pump(.2);send(b"\r")
 await_text("IMAGE_COMPLETE_12")
 assert view().count("1 image attached")==2,"reopened transcript lost image indicators: "+view()
 (root/"images-reopened.txt").write_text(view())
 send(b"\t");send(b"verify research restrictions\r");await_text("RESEARCH_COMPLETE")
 assert not (work/"research-must-not-exist").exists()
 assert (work/"joke file.md").read_text()=="final café\n"
 assert not (work/"after-tab.txt").exists()
 send(b"\t");send(b"go ahead\r");await_text("Permission")
 assert not (work/"after-tab.txt").exists()
 send(b"\x1b[B\r");await_text("FULL_TOOLS_COMPLETE")
 assert (work/"after-tab.txt").read_bytes()==b"allowed"
 assert not failures,failures
 records=[json.loads(line) for line in fixture.read_text().splitlines()]
 # Replaying images and switching modes both preserve the earlier request.
 traces=[e["rawResponse"]["cache_trace"] for e in records if e.get("message",{}).get("role")=="assistant" and "rawResponse" in e]
 assert len(traces)==16 and all(t.get("prefix")=="same" for t in traces[1:]),traces
 results=[e["message"]["text"] for e in records if e.get("message",{}).get("role")=="toolResult"]
 assert len(results)==14,len(results)
 vision_result=next(e["message"] for e in records if e.get("message",{}).get("toolCallId")=="research-vision")
 assert len(vision_result["images"])==1,vision_result
 assert Path(vision_result["images"][0]).read_bytes()==base64.b64decode(PNG)
 assert results[0]==f"\n\nbefore café\n[{work / 'joke file.md'} offset=1 limit=2000 shown=1-3 total=3 truncated=false next=- final_newline=true]",repr(results[0])
 piped=subprocess.run([binary],input=":yolo\nverify piped tools\n:q\n",text=True,cwd=work,env=env,capture_output=True,timeout=15)
 assert piped.returncode==0 and "PIPED_COMPLETE" in piped.stdout,(piped.stdout,piped.stderr,failures)
 assert "piped runs stay restricted" in piped.stdout,piped.stdout
 assert not (work/"piped-must-not-exist").exists()
 assert (work/"joke file.md").read_text()=="final café\n"
 assert not failures,failures
 (root/"piped-output.txt").write_text(piped.stdout)
 (root/"provider-requests.json").write_text(json.dumps(requests,indent=2,ensure_ascii=False))
 (root/"final-screen.txt").write_text(view())
 print("PASS: installed read/glob/grep/write/edit/bash; deny/once/session, protected refusal, long approvals at three sizes and delayed approval beyond command deadline.")
 print("PASS: @ insertion and pasted filtering, quoted :img, one clipboard attachment, exact image payloads and durable tool results; autonomous vision in discuss mode, research dispatch and piped-tool refusals.")
 print("PASS: stable interactive tools and messages across both Tab directions, discuss refusals and approved full-mode write.")
 print("Fixture:",root)

finally:
    image_reply_release.set()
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

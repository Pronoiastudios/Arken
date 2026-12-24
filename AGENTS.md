# AGENTS.md — working on Arken

Read this before changing Arken. Use [CONTRIBUTING.md](CONTRIBUTING.md)
to check scope and [the design guide](docs/DESIGN.md#backend-overview)
to find the implementation and the reasons for its constraints. The
[user guide](docs/USAGE.md) covers setup and controls.

Keep one Go application, one provider path through OpenRouter, direct
tools, local SearXNG search and the Bubble Tea interface. Preserve the
established TUI. Discuss changes to its design and new features with the
maintainer before implementing them. Independent forks can choose their
own direction under [LICENSE](LICENSE) and [NAMING.md](NAMING.md).

## Hard boundaries

These are not preferences. They are about the user's money, privacy, and machine.

- **Protected paths.** Path protection fails closed and survives `:yolo`. Never
  weaken it, never probe a protected path to see if it holds, and never inherit
  `OPENROUTER_API_KEY` into a shell.
- **Piped input.** Enforce Discuss and deny Bash, Edit, Write and web
  fetches even under YOLO. Keep local reads and searches available.
  `Agent.RunTurn` bypasses the service queue. Use the TUI to test approval
  and execution of gated tools.
- **Secrets in output.** Credentials never appear in prompts, fixtures, evidence,
  or logs. `config.toml` is not a scratch file to cat.

## Verify freely, and how

Match verification to the change. For documentation, check wording, examples
and links. For runtime changes, rebuild from the repository root. Once
dependencies are cached, run Go checks offline.

```sh
unset OPENROUTER_API_KEY
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
go build -trimpath -buildvcs=false -o arken .
go test ./...
go vet ./...
go test -race ./...        # lifecycle, queue and concurrency changes
export PATH="$PWD:$PATH"
command -v arken           # verify it resolves to this build
```

Use local fake providers, isolated `ARKEN_HOME` directories and synthetic
fixtures. Run offline unless the user explicitly requests a live check.
Never use personal sessions, credentials, protected files or the user's
clipboard as test data. Restore temporary configuration and prompt edits
byte for byte. Report which checks ran, what they established and whether
you reviewed the interface visually.

### Probes, matched to the change

After rebuilding, run the probe that covers what you touched. They use isolated
synthetic sessions and fake providers, retain fixtures in `/tmp/arken-*`, and
leave your real sessions alone. Terminal probes need
`uv run --offline --isolated --with pyte` in front of the script path.

| Probe | Covers |
| --- | --- |
| `scripts/backend_probe.py` | Compaction, staging, exact tool/reasoning replay, stable prefix, corrupt-context refusal |
| `scripts/context_probe.py` | Context rejection and retry, no repeated tool execution, history intact, cache reporting |
| `scripts/local_tools_probe.py` | The six local tools, approval scope, path protection, discuss and piped refusals, images |
| `scripts/cli_probe.py` | Piped SIGTERM settlement, `:last` on the active branch, resuming a healthy session past a damaged newest header |
| `scripts/viewport_probe.py` | Transcript, selection, copying, scrolling, streaming, resize. Flags cover provider recovery, maintenance, TUI audit, hints, branch picker. `--preferences` covers TOML defaults and overrides |
| `scripts/picker_probe.py` | Resume/search, directory and model pickers, `@` insertion, export |
| `scripts/web_probe.py` | Search, approval, fetch, cached search, PDF extraction and saved-file integrity |

If the sandbox blocks localhost or Bubblewrap, report the limitation and
verify with appropriate host access. Keep the provider pointed at the fixture.
Check layout changes at 100×30, 80×24 and 55×18, plus 55×14 for the branch
picker. Record smaller sizes separately if tested.

`TestWebLiveSmoke` is separate from the offline checks. Only set
`ARKEN_WEB_SMOKE_URL` for an explicitly requested live SearXNG check.
`ARKEN_WEB_SMOKE_SERVICE` and `ARKEN_WEB_SMOKE_CATEGORIES` are optional.

### Test hygiene

Reproduce the problem and check the same case after the fix. Add a test
when you can name a wrong change it would catch. Pay particular attention
to silent failures such as lost writes, stale approvals or changing the
beginning of every request. Avoid pinning incidental behaviour.

Exercise interacting operations together. For example, when changing turn
completion, check cancellation, delayed approvals, queued input and storage
failure in the same run. A passing test covers only what it actually checks.

### Writing tool guidance

Start with a real task. Follow the tool call through its result and find the
step someone could get wrong. Write what you'd ask a colleague to do there.
Name the argument to set or the result to look for, then give the next action.
Keep tool-specific advice in its description and shared advice in the system
prompt. Try the steps on a small example, including the case that went wrong.

### What Arken says to the model

Arken should leave the purpose of the conversation to the user and
the model. Even a small piece of harness wording can suggest an
intention, a preferred response or a next step that neither chose.

Before adding model-facing text, follow it into the actual request.
Check its role, where it appears, how often it recurs, and whether it
survives replay or summarization.

- State capabilities, restrictions, provenance and outcomes plainly.
  A mode change says which tools are available. It says nothing about
  why the user changed modes or what they want to happen next.
- Keep interface instructions in the interface. A model need not
  advertise a keyboard shortcut or explain how to operate Arken.
- Give instructions where the mechanism requires them. Tool usage,
  permission boundaries and interrupted-response recovery have
  specific purposes. Keep the guidance within that purpose.
- Take particular care with messages delivered under the user role.
  Make their origin clear. Keep display advice out of model context.

When reviewing a phrase, imagine two users doing different things
under the same conditions. Does the wording favour one user's
intentions over the other's? Could Arken provide the necessary
information without making that choice?

## Invariants

### The request and the cache

- Build each request from the saved session and active branch. Preserve
  the session ID, saved start time, tool definitions, original tool arguments,
  supported reasoning and tool-result text. Keep the current clock and
  machine timezone out of the prefix. See [request construction](docs/DESIGN.md#prompt-and-authority).
- Keep the built-in message first. Only append explicitly chosen instruction
  files. Keep prompts in the user role and display metadata out of the
  request. Keep the fixed-order tool status lines inside the result text.
- Omit unset temperature. Send no manual cache markers. Use reported
  [cache and cost data](docs/DESIGN.md#cache-and-accounting). Preserve the
  difference between zero, missing data and a failed request.

### Sessions and execution

- Preserve original messages. Use the complete tree for accounting, the
  chronological branch for settings and export, and the active context for
  the model and transcript. Reject invalid compaction cuts.
- Keep entry append and leaf selection under the same lock and flush.
  Stop work on uncertain persistence. A failed operation and a user
  cancellation must remain distinguishable.
- Submit interactive work through `Service.Send`. Keep turn ownership across
  tool, network and approval waits. Cancellation must stay available.
  Settle received work before promoting queued prompts.
- Never run incomplete calls. Give each saved call a result, recording
  interruptions truthfully. Never repeat a tool execution to recover a
  provider request. See [execution and replay](docs/DESIGN.md#sessions-and-execution).

### Compaction and summaries

- Keep the latest user/tool turn intact. Never split a pending exchange.
  Include tool calls, reasoning and images in estimates.
- Allow at most one automatic compaction per turn. Only an explicit input
  context rejection before any generated output permits the extra
  [recovery attempt](docs/DESIGN.md#compaction-and-branch-summaries).
- Use the session model and shared summary instructions. Preserve history
  if the summary cannot fit or finish. Keep branch handoffs historical.
  A decision made on another branch grants no authority here.

### Tools and permissions

- Preserve the fixed [tool set and limits](docs/DESIGN.md#tools-and-permissions).
  Interactive Discuss keeps definitions stable and blocks Bash, Edit and
  Write at dispatch. Plain search and unprotected reads are ungated.
  Web fetches require approval in both interactive modes.
- Bind approvals to the waiting session, turn, tool, context and model.
  Recheck authority, blocked tools and protected paths after waiting.
  Approval waits never expire or consume a shell runtime deadline.
- Clear individual grants on model change. Derive trust from the selected
  model and configuration. Discuss disables YOLO. Leaving Discuss keeps it
  off. Preserve branch settings through resume and compaction.
- Fail closed on unresolved protection. Prune protected trees before
  discovery, check file and image access, and mask protected roots in
  Bubblewrap. Keep process isolation even with an empty protection list.
  Only the user chooses the destination of `:export`.
- Keep background jobs isolated and owned by the Arken process. Canceling
  a turn leaves accepted jobs running. Stop and reap them on shutdown.

### Prompt, images, and web

- Keep one `web` definition. Preserve session ownership of search
  references, network checks on redirects and local cache protection.
- Keep image snapshots with their owning entries. Report missing images
  explicitly. Never infer provider delivery from the attachment count.
- Keep [PDF parsing](docs/DESIGN.md#web-search-and-fetch) in the isolated
  worker. Preserve early startup, resource limits, cancellation and child
  cleanup. Retain the saved original on failure.

### Time and cancellation

- Preserve user cancellation throughout long operations. Keep setup
  deadlines, opt-in runtime limits and provider retries separate. Follow
  the [retry rules](docs/DESIGN.md#time-and-cancellation).
- Keep partial responses on disk. Ask the model to continue after partial
  output. Never replay incomplete reasoning or tool fragments.
- Repetition warnings are advisory. Leave the decision to stop to the user.

### Transcript and display

- The session tree is authoritative. The displayed history is derived. Match
  blocks by identity, never by equal text. Events and permission requests belong
  to a session and turn, so an expired event cannot clear newer work.
- Drawing, hit testing, folding, search, and selection consume one layout snapshot
  with stable block identities and terminal-cell mappings. Copy whole Unicode
  graphemes from a held layout, with no ANSI styling and no false wrap newlines.
  A drag holds an immutable layout while execution continues. Success clears the
  selection, failure keeps it for retry.
- Equal source, width, and style yield equal Markdown rows across cold, cached,
  live, and settled renders. Cache unchanged blocks. Render changed blocks in
  full. Blank lines are not proof that Markdown prefixes are stable — a later
  reference definition can change earlier rendering.
- Follow arriving content at the live edge. Scrolling up pauses follow. Ordinary
  completion returns to the bottom except during search or selection, or when
  `completion_scroll="preserve"` keeps a paused reading position. `End`
  releases a held selection. Reflow preserves a reading anchor.
- Coalesce paints, never conversation facts. One background renderer operates on
  owned snapshots and rejects stale branch/width/fold results. Paint and mouse
  motion never read session files or rerender unchanged history.
- Escape resolves in order: focused dialog or search, then selection, then
  active-turn cancellation, then idle draft and attachments. It preserves queued
  prompts. `Ctrl+Escape` is the separate queued-message control.
- Styling lives in `tui/styles.go`.

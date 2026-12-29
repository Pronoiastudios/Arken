# Arken design

This guide follows an interactive turn from submission to disk, through
OpenRouter and back to the terminal. Use [AGENTS.md](../AGENTS.md) for
change and verification rules, [USAGE.md](USAGE.md) for controls and
[INSTRUCTIONS.md](INSTRUCTIONS.md) for the actual messages and tool schemas.

[Execution](#sessions-and-execution) · [Requests](#prompt-and-authority) ·
[Compaction](#compaction-and-branch-summaries) · [Tools](#tools-and-permissions) ·
[Images](#file-mentions-and-images) · [Web](#web-search-and-fetch) ·
[Recovery](#time-and-cancellation) · [Accounting](#cache-and-accounting) ·
[Interface](#interface)

## Backend overview

Arken is a single Go application. The session log is the durable record.
The model and terminal use different views of it. Branching changes which
path is selected. Compaction changes how much of that path the model sees.
Both preserve the original conversation.

1. The service accepts the prompt and image snapshots, or queues them behind
   active work. It loads the selected branch and repairs complete tool calls
   left without results by an interruption.
2. The agent checks context growth and constructs the request from the stable
   instructions, active context, branch settings, and available tool definitions.
3. The provider streams text, reasoning, and tool calls. Complete calls are
   validated, saved, and dispatched through permission and path checks. Saved
   results feed the next request until the model finishes or work stops.
4. Completion, cancellation, or failure settles received work before the next
   queued prompt starts. An uncertain save blocks further execution.

| Responsibility | Main implementation |
| --- | --- |
| Execution, queue and operation ownership | [agent/service.go](../agent/service.go) |
| Request construction, replay and tool loop | [agent/context.go](../agent/context.go), [agent/reasoning.go](../agent/reasoning.go), [agent/loop.go](../agent/loop.go) |
| OpenRouter streaming and response assembly | [agent/openrouter.go](../agent/openrouter.go) |
| Durable tree, active context and branch settings | [session/jsonl.go](../session/jsonl.go), [agent/state.go](../agent/state.go) |
| Compaction, branch handoffs and shared summarizer | [agent/compact.go](../agent/compact.go), [agent/branch.go](../agent/branch.go), [agent/summary.go](../agent/summary.go) |
| Budget estimates and summary sources | [agent/budget.go](../agent/budget.go), [agent/summary_source.go](../agent/summary_source.go) |
| Model capabilities and context windows | [agent/models.go](../agent/models.go) |
| TUI state, routing and transcript rendering | [tui/mainscreen.go](../tui/mainscreen.go), [tui/main_update.go](../tui/main_update.go), [tui/viewport_body.go](../tui/viewport_body.go) |
| Web dispatch, fetch and extraction | [tools/websearch.go](../tools/websearch.go), [tools/web_fetch.go](../tools/web_fetch.go), [tools/web_html.go](../tools/web_html.go), [tools/web_pdf.go](../tools/web_pdf.go) |
| Tools, permissions and protected paths | [tools/](../tools/) |
| Isolated PDF parsing and resource limits | [tools/pdf_worker.go](../tools/pdf_worker.go), [tools/pdf_worker_linux.go](../tools/pdf_worker_linux.go) |

## Sessions and execution

A JSONL header identifies the session and its working folder. Entries link
through `parentId`. A selected leaf identifies the active branch. The
[storage guide](STORAGE.md) covers paths, permissions and backups.

| View | Purpose |
| --- | --- |
| Entire JSONL tree, including other branches and accounting records | Durable originals and session-wide spend |
| Full chronological path to the selected leaf | Branch model/effort/discuss state, navigation and full-branch export |
| Compaction-aware active path | Ordinary model context and transcript display |

Each encoded record, including its newline, must fit the loader’s 64 MiB
limit. The writer rejects an oversized batch before appending any of it.
Appending an entry and selecting its leaf share a single locked write and
flush. A failed flush leaves the result uncertain, so execution stops.
Unreadable branch state revokes grants.

Sessions sort by creation time, including fractional seconds. The session
list reports unreadable headers and the model picker reports sessions it
skipped when finding recent models. Piped `-last` tries the newest session
first, checks its log and selected branch, and reports any sessions it skips.
The `:last` command returns the latest nonblank assistant text on that branch.

### Ownership and cancellation

`agent.Service` serializes interactive turns and maintenance operations.
`Send` submits work to a FIFO queue. A worker settles durable work and
publishes the terminal event before the next prompt can run. The TUI reads
one event stream and checks session, operation, turn and block identities
before applying updates.

| Owner | What it serializes or cancels |
| --- | --- |
| `Agent.operationMu` | Whole turns and changes to shared execution settings |
| `Agent.sessionLocks` | Same-session branch/leaf mutations. Holders and waiters share one identity, removed when idle |
| `Service.mu` | Scheduling, turn/maintenance identities, and pending permission decisions. No model-history load while held |
| `Agent.windowMu` | Cached model metadata. Released for network discovery |
| `Agent.Interrupt` | The executing RunTurn, whether CLI- or service-owned |
| `Service.CancelTurn` | One matching scheduled turn, including before RunTurn starts. Excludes maintenance |
| `Service.CancelActive` / `Maintenance.Cancel` | The session's active operation / that exact maintenance operation |
| `DropHead` / `ClearQueue` | Work that has not started and therefore has no running turn context |

A turn holds `operationMu` across network and approval waits because it
shares a tool registry with other operations. The TUI checks busy state
before changing settings, branching or compacting. A separate cancellation
lock lets the user interrupt a blocked turn. A filesystem lease excludes
other writers for the session during a turn, maintenance or deletion. Other
processes can read the log. Process exit releases the lease.

A blocked session refuses new submissions and preserves pending attachments.
After a storage failure, queued prompts remain available to inspect or drop.
Shutdown stops promotion and cancels active work. The queue lives in memory.
Arken settles active work on orderly exit but has no per-token crash journal.

Piped input calls `Agent.RunTurn` directly. It bypasses the queue and approval
dialogs and enforces Discuss without changing the saved interactive mode.
Local reads, file searches and supported image inspection stay available.
The [piped web tool](INSTRUCTIONS.md#the-tool-schema) permits source
discovery and search only. SIGINT cancels current work.
SIGTERM stops input and settles the turn before cleanup. Any
failed prompt sets exit status 1. Terminal output escapes control characters
in live answers and `:last`. Redirected output preserves the original text.

### Streaming and replay

Arken assembles multiline SSE events, buffering answer text and reasoning
until the response settles. It saves received content, the stop reason and
reported usage on interruption or failure. Malformed tool identities or
arguments fail at the provider boundary. Response size, call count and display
part limits stop further accumulation and mark accepted output partial.
Unfinished calls never run.

Each complete saved call needs a result. After interruption, recovery fills
missing results with an explicit interruption record. On replay each result
follows its own assistant call even if its disk entry came after a later
note. Compaction cannot split such an exchange. `argumentsText` preserves
the exact argument string alongside parsed JSON so replay retains whitespace.

Structured reasoning is assembled by block identity. Different indices
stay distinct, large integer indices retain precision and malformed indices
remain separate. An unindexed block may join a matching indexed continuation
only when the identity metadata agrees. Incomplete reasoning stays local.

The saved request model determines how to replay reasoning. For the same
model, Arken keeps native blocks and omits the scalar `reasoning` only if
it exactly duplicates readable `reasoning_details`. Storage keeps both.
On a known model switch, readable reasoning becomes attributed historical
text and opaque or signed state stays out of that request. Switching back
can restore native replay. For older entries Arken uses recorded model
changes where available. Aliases and provider routing can still change
compatibility without a model change in the log.

## Prompt and authority

[main.go](../main.go) embeds [one template](../system-prompt.md). At startup,
Arken selects the interactive or piped paragraph about tool availability.
It then appends the configured file verbatim. Interactive
overrides replace the selection of extra files across all branches.
[Instruction loading](../agent/instructions.go) joins them in order with
blank lines, preserving their whitespace. The system message stays outside
the history subject to compaction.

Startup and the picker both require regular files outside protected paths,
nonblank UTF-8 text without NUL bytes and at most 1 MiB in total. An invalid
configured file stops startup. Recursive discovery skips directory symlinks.
Apply checks the bytes against any preview and rechecks them on confirmation
under the session lease. A changed selection in an existing conversation can
invalidate cached input. The approved text stays in memory between turns.
After restart, missing or changed files in a saved override block submission
before the user message is appended. See [selection storage](STORAGE.md#configuration-and-prompts).

[Request construction](../agent/context.go) adds the saved working directory
and session start before the active conversation. An invalid or missing start
time is omitted. Using the saved time avoids changing the entire prefix at
midnight, on resume or after a timezone change.

Interactive requests keep tool declarations stable across mode changes. Arken
places a separate user-role message, `[Arken: Discuss mode enabled.]` or
`[Arken: Full tools enabled.]`, immediately before the first retained user
message and each user message whose mode differs from the preceding one.
The chronological branch determines each turn’s mode before compaction is
applied. Toggling twice between submissions adds no notice. Notices exist
only in the outgoing request. The stored conversation, exports and summary
source retain the original messages. The registry enforces the restriction
even when the model ignores the announcement. Piped runs omit notices and
the three restricted tool definitions. Arken marks new piped user messages
with `piped: true` so later interactive replay announces discuss mode for
those turns without changing the branch preference. Older messages lack
this marker and continue to follow the saved branch setting.

The selected files have system authority. Conversation prompts retain user
authority. Project files read by tools are results. They can guide work
within scope but cannot grant permissions or expand it. There is no automatic
cross-conversation memory writer.

### Model settings

Model and effort changes follow the chronological branch even when an older
setting is outside active context. A model change clears the effort pin.
A new session seeded from an existing one inherits folder and model only.
An explicit effort choice, including the provider default, takes precedence
over TOML. Both ordinary requests and summaries omit unset temperature.

OpenRouter's explicit `supported_efforts: null` means all gateway efforts are
accepted. An omitted field means no effort selector is advertised. Arken keeps
that distinction through catalogue caching. `default_enabled` is also kept
distinct from an omitted value. Omission means the provider's default is
unknown, while explicit `false` means reasoning starts off. Mandatory reasoning
excludes `none`, and a non-mandatory model exposes the provider's off control.

Model metadata gates the effort sent on the wire. An unsupported pin
remains in history while the request falls back to the provider default.
The effort picker revalidates the session model and current capabilities
before saving. Displaying or hiding reasoning never changes this setting.

## Compaction and branch summaries

### Selecting a cut

Each cut applies to the previously visible context. Applying it to the full
log could resurrect earlier summaries. A missing, empty, forward or already
removed cut target stops projection with an error. Users can still export the
chronological branch or navigate to an intact ancestor.

The trigger is the smaller of `compact_at_tokens` (when set) and the model
window less a reserve. The reserve is 20% through 200,000 tokens and 20,000
tokens above that. The recent verbatim tail targets 40% of the trigger up to
60,000 estimated tokens. Keeping six entries and complete turns can exceed
the target. If space is short, Arken can retain fewer complete older turns.
The latest user/tool turn stays intact. A cut moves back to a user-message
boundary or a note or summary rendered as one.

Automatic compaction checks before provider requests, adding estimated assistant
output and subsequent input/tool results to the last measured provider input.
Each new assistant reply records the byte count of the system message it used.
When that size changes, Arken adjusts the estimate by one token per four bytes
of difference. Provider usage stays unchanged. For replies without a recorded
size, the first picker change saves the previous approved prompt size as an
approximation across branches. If that prompt is unavailable, Arken waits for
a fresh measurement.

Automatic compaction runs at most once per user turn, including between
completed tool batches. It preserves the entire active user/tool turn. Compaction and model changes
invalidate the measurement. With no current measurement, no automatic cut is
triggered from estimates alone.

One explicit input context rejection permits one extra recovery attempt per
turn, even after a model switch or automatic compaction. Arken aims to keep
at most half the estimated history within the usual tail target and retries
without appending the user message or executing tools again. Any generated
text, reasoning or tool output disqualifies this retry. Body-size, output
and rate limits also do not qualify. If the current turn cannot fit, history
remains available to switch models or branch before that turn.

### Changing branches

Branching from a conversation message selects its parent so the next prompt
can replace that message's continuation. Selecting the active leaf is a no-op.
An interrupted reply with no saved assistant message is a separate branch
target: selecting its cancellation record forks from that record's parent,
including when the cancellation is the current leaf. Completed tool results
before that reply remain in the destination context.
An optional summary carries useful work
from the abandoned span into the destination branch. It uses the source model
and supported effort pin, but budgets its output for the destination context.
A failed or canceled summary does not move the selected leaf.

A branch summary uses original messages, custom notes and handoffs from the
divergent span. It excludes shared ancestors, duplicate compaction summaries
and accounting records. Labels identify work from another branch as historical.
It cannot authorize an action in the destination.

### Producing a summary

A separate request uses the session model, its supported effort choice and
only the [summary instructions](INSTRUCTIONS.md#what-happens-during-compaction)
as the system message. Source material includes answers, tool results and
complete readable reasoning marked tentative. Encrypted or incomplete
reasoning is excluded. Each image stays with its caption, including during
staging. Missing snapshots are marked unavailable. An image too large for
the budget stops summarization.

The target is 256 tokens plus one sixteenth of estimated source tokens,
capped by 4,096 tokens, available destination room and a quarter of the
source (with a 128-token allowance for small sources). Destination room
accounts for system instructions, orientation, tools, retained turns and
the model reserve. Text and image estimates are approximate. Providers may
share output budgets between text and reasoning, so Arken checks summary
size after generation instead of imposing a small API output cap.

Only sources too large for one request need staged reduction. Each stage
uses the same budget rule. Stop after 12 levels or if reduction stalls.
If even the instructions and merge suffix exceed the available budget,
fail before contacting the provider. Oversized, filtered and incomplete
summaries leave the existing history in place. Returned usage still counts.
A completed summary can misstate decisions. The original turns remain
available for checking.

New compaction and branch-summary entries record the selected summarizer model
and a SHA-256 fingerprint of the final request's instruction strings
(`summaryPromptHash`). Intermediate and failed calls retain their instruction
hash on their provider-usage record when response accounting can be saved.
Branch-summary provenance never changes the destination
branch's selected model. Older entries remain readable without those fields.

## Tools and permissions

The registry exposes `read`, `glob`, `grep`, `bash`, `edit`, `write` and
`web`, plus `vision` for models with confirmed image input. See the
[tool schema](INSTRUCTIONS.md#the-tool-schema) for model-facing arguments
and [permissions](USAGE.md#permissions) for the choices shown to users.

### Approvals and path checks

Local reads and plain search run without a prompt. Bash, Edit, Write and
interactive web fetches pass through approval gates. Interactive Discuss
blocks Bash, Edit and Write even with a grant. A web fetch grant spans
destinations and both modes. Edit and Write grants are separate and apply
again on returning to full tools. Bash’s third choice approves the command
and enables YOLO for all tools without creating a separate Bash grant.

The waiting gate checks the session, turn, model, tool and context before
committing a grant. A late reply cannot authorize another request. Path and
mode checks run again after waiting. Approval has no timer. Command and
fetch deadlines start only after approval. The dialog escapes control
characters and keeps the choices visible while details scroll.

Changing models discards individual grants and derives trust from
`trusted_models`. Entering Discuss disables YOLO. Leaving keeps it off.
Explicitly confirming YOLO leaves Discuss. Disabling YOLO preserves
individual grants. New sessions honour `start_in_discuss`. Branches
restore their saved mode. Older sessions without a recorded mode resume
restricted.

`protected_paths` supplies the entire protection list. No implicit path is
added. Protection remains in force under YOLO and fails closed on resolution
errors. Different operations enforce it at different points.

| Operation | Enforcement |
| --- | --- |
| File tools and local images | Check explicit targets, including direct tool entry points. |
| Discovery | Prune protected trees before descent. Searches with only protected matches return an empty result. Invalid protection settings stop discovery. When a single entry cannot be resolved, `glob`, `grep` and the `@` finder skip it, keep readable matches and report an incomplete search. |
| Bash | Mask protected roots in Bubblewrap. Refuse execution without isolation, even for an empty list. Never inherit `OPENROUTER_API_KEY`. |
| Web | Check cache paths including individual files during refresh and cleanup. Apply separate [network checks](#web-search-and-fetch) to URLs. |
| User-directed `:export` | The user chooses the destination outside model-tool checks. Refuse overwrites and create owner-only files. |

These protections are path based. Hard-link aliases and concurrent changes
remain limitations. A full branch export includes original turns and
chronological compaction summaries and excludes reasoning.

### Local file operations

Stored tool results replay verbatim. Machine status lines use a fixed field
order within `Content`. `read` always includes its footer. Bash, grep and
glob add one only for a nonzero exit, truncation or more results.

- `read` paginates at whole lines, preserving their bytes. The default is
  2,000 lines and 256 KiB. An explicit limit can raise this to 10,000 lines
  and 1 MiB. Refuse a selected line larger than the cap and nonregular
  files, including a FIFO substituted between stat and open. The footer’s
  `final_newline` describes the whole file even for an intermediate page.
- `grep` keeps indentation. Lines clipped after 500 characters are previews.
  Show 100 matches by default, up to 500. The walk caps at 20,000 candidate
  files and reports incomplete searches. `glob` sorts and shows up to 200
  matches, with a lower bound on totals beyond the 100,000 scan guard.
  An unreadable search root fails the glob. For unreadable subfolders,
  keep the matches found elsewhere and report the gaps.
  Broad traversal skips directory symlinks, `.git` and `node_modules`.
  Explicit patterns may include the latter two.
- `edit` and `write` distinguish missing content from an explicit empty
  string. They follow symlinks to regular files, preserving the link and
  target permissions. Refuse dangling links and special files. Require
  exact edits and limit both input and output to 16 MiB for `edit`.
  Ambiguous matches return up to five previews. Approval shows the final
  newline status of a write or of both sides of an edit. Mark a clipped
  first line and count only fully hidden lines as omitted.
  Check cancellation before atomic replacement.
  Concurrent writers can still change a file between checks.

### Shell and job lifetime

One Bubblewrap mask covers a protected folder and all its descendants.
For a missing protected path, Bash hides the nearest existing parent
for that launch. Arken creates no placeholder on the host. If the mask
would hide the working folder, Arken refuses the command.

Foreground and background Bash commands start in a new OS session without
a controlling terminal. Helpers that open `/dev/tty` cannot write over the
interface or read its keystrokes. Arken captures stdout and stderr together.

Bash uses `pipefail`. The first 1 MiB of combined output is retained.
Drain excess output and report truncation even on cancellation. A nonzero
exit is a tool result with exit status. Failure to launch, timeout and
cancellation are tool errors.

An accepted background command owns a sandbox across turns. The model
can list, inspect or stop its session’s jobs through the Bash gate. A
timed output wait returns current status on expiry and leaves the job
running. The user’s [job controls](USAGE.md#background-jobs) span the
process. Inspections return the latest 16 KiB of retained output. Arken
keeps the latest 32 completed jobs and never evicts active jobs.

Canceling a turn stops foreground commands. Only an explicit stop, a job’s
own runtime deadline or application shutdown terminates a running background
job and its children. The job manager exists only in memory.

## File mentions and images

The `@` finder inserts a quoted path when necessary. It never injects file
contents. Each opening scans the session folder breadth first, skipping
special files, directory symlinks, protected trees, `.git` and `node_modules`.
Batches preserve the selection. Closing drops outstanding results. A path
that cannot fit leaves the draft and finder intact.

Attachments are snapshotted for queueing and replay. Attachment, snapshot
and replay validation check path protection, regular files, a 5 MiB limit
and PNG, JPEG, WebP or GIF signatures. A signature cannot establish that
a decoder will accept a damaged file. The displayed count describes stored
attachments. It cannot establish provider delivery.

Arken removes temporary files it created from clipboard pixels after a
successful snapshot, when attachments are cleared or on orderly shutdown.
If a group of attachments fails, valid staged images remain available for
retry. Attaching an existing file leaves the original in place.

A tool’s image belongs to its result entry. OpenRouter tool messages carry
text, so native images follow the complete result group in a labelled
user-role message with the tool call ID. The image remains source material.
Explicit attachments use the original filename in their captions. Missing
snapshots are marked unavailable.

| Model metadata | User attachment | Image from a tool |
| --- | --- | --- |
| Confirmed image input | Native image | Native image |
| Unknown input | Native image | Label only |
| Text only | Label only | Label only |

Replay and summaries use the same capability checks. A model change can
restore native access to a saved snapshot. Context estimates include
captions and labels even when the image is omitted.

## Web search and fetch

### Discovery and result ownership

One `web` definition covers discovery and search, plus fetch and save in
interactive sessions. See [SearXNG](SEARXNG.md) for setup, source selection,
examples and profile checks.

Discovery reads `/config` under a five-second budget. It preserves current
result references. An empty search with engine failures can use discovery
to suggest untried sources without resending the query. Partial hits retain
engine errors. Configured timeouts and overload responses get one retry.
A date-filter fallback is disclosed in the result and its cached copy.

Positive searches are cached for five minutes, up to 50 entries. Query
case matters. Cache structured results before assigning references so
even a hit creates fresh ones. References belong to the latest completed
search in that session. A stale reference fails instead of identifying
a different URL after another search, branch change or restart.

Keep the highest-ranked result for duplicate URLs, filling missing metadata
from later records. Preserve separate links for distinct assets and
alternate formats. Within one assistant message only, abbreviate identical
snippets and mark repeated addresses. Never cache these abbreviations.
Metadata alone cannot trigger a download.

### Fetch boundaries

Private-address protection checks redirect targets and pins connections to vetted
DNS answers. Failed connections can try another permitted answer, within a time
budget. With private fetching disabled, page fetches connect directly: an
environment proxy would resolve the target again and defeat that protection.
Credential-bearing redirects are refused, and cross-origin redirects omit the
`Referer` header. Optional fetch deadlines include initial DNS,
but start only after permission is granted. Waiting at the approval dialog does
not spend the fetch timeout. Explicit cancellation still cancels the turn.

Fetch references are rechecked after approval. Commons licence metadata
uses a generated API URL shown for approval and a cache entry separate
from the raw response. Report supplied terms without inferring missing ones.

HTML extraction preserves code spacing, empty table cells, linked resources
and supplied citation metadata. Resolve relative links against the page
base. Prefer article or main content and check for missed body text when
that selection is sparse. Sniffed HTML and XHTML use HTML link handling.
Explicit plain text, JSON and XML retain literal markup. Text truncation
occurs at the configured character cap. Empty or navigation-only extractions
skip the cache. Recognised challenges fail before saving or caching.

Fetch text lives in memory for ten minutes, up to 20 entries of 256 KiB.
A refresh bypasses cache including date-filter fallback. A failed refresh
leaves prior successes available. Saved downloads and parsed results have
different keys. Explicit raw saves allow up to 50 MiB, subject to the lower
PDF cap. Cached images and files use content hashes in place of server
filenames and share the [disk budget](STORAGE.md#keeping-and-clearing-files).

### Isolated PDF extraction

Content type or a PDF signature selects the PDF download budget. A filename
alone is insufficient. The SHA-256 digest of the bytes names the saved PDF.
A revised PDF at the same URL gets a new path. Both versions count towards
the disk budget. The saved file and session folder are checked on reuse.
Extraction reads embedded text and reports truncation, page count,
source URL and the saved location. HTML fetches do not execute JavaScript.
There is no OCR.

PDF text extraction runs in a separate process using an internal mode of the same
Arken binary. It is part of the approved web fetch and remains available in
discuss mode, without shell access or another permission prompt. The worker
receives the downloaded bytes and extraction limits through stdin. It never loads
session configuration or credentials. Bubblewrap gives this worker a private
network and process namespace, with read-only mounts for the executable and
system libraries. The worker's environment is restricted to locale and Go
runtime limits. If the sandbox cannot start, the fetch keeps the saved PDF
and reports the extraction failure.

The extraction budget covers startup, parsing and cleanup, independently
of download and approval. It defaults to 300 seconds. Cancellation or
expiry kills and reaps the worker even during a native call. Never close
a live native document from another goroutine. Parsing stops once enough
text is available and refuses documents above 2,000 pages.

The Linux worker limits additional writable allocations and address-space growth to
1 GiB above startup usage, subject to tighter inherited limits. Disable
core dumps and refuse extraction if limits cannot be established. Bound and
validate the worker’s output in the parent. Failed extraction keeps the
saved file and cannot populate a successful extraction cache.

## Time and cancellation

Shell commands, web searches and downloads, provider headers and streams,
and search-service startup have no default overall deadline. An explicit
`timeout_seconds` for Bash or the configured search and fetch timeouts
can bound them. The latter accept up to 86,400 seconds, with zero disabling
the deadline. Users can cancel throughout. Independent setup and cleanup
limits keep stalled operations from holding resources.

| Operation | Bound |
| --- | --- |
| TCP attempt or TLS handshake | 30 seconds each |
| Fetch DNS and dial sequence | 60 seconds, separate from reading the body |
| SearXNG health probe / shutdown | 5 seconds / 10 seconds |
| Bash pipe drain after exit or cancellation | 2 seconds |
| Background model catalogue refresh | 60 seconds, then cached or configured fallback |

A context-window lookup inside a turn or compaction inherits cancellation.
It releases the metadata lock while waiting and never caches a guessed
window as authoritative. Search-service shutdown stops a service that
Arken started even if its readiness check failed.

### Retry allowances

Ordinary conversation turns allow two reconnects after temporary network
failures, premature stream closure, HTTP 408/500/502/503/504/529, or equivalent
typed SSE server and overload errors. Delays are 1s then 2s, respecting a longer
`Retry-After`. A 402 whose metadata says `openrouter_in_flight_budget` shares
these two reconnects when it supplies a usable `Retry-After`. Other 402s end the
request. This allowance covers the whole turn, including intervening tool batches.

Rate limits (HTTP 429 or a typed rate-limit error) have their own two retries.
A completed provider response restores that allowance for the next request.
Arken waits for the later of a usable `Retry-After` and OpenRouter's
`X-RateLimit-Reset` when both are present. For HTTP and streamed errors, it
checks the response headers first and uses error metadata headers when the
response headers give no usable delay. Without a future retry time, delays
are 5s then 60s. For every retryable provider error, a stated wait over three
minutes ends the request immediately and reports the UTC retry time. Daily rate
limits always end the request and report the retry time when known. The credential service forwards
both headers. Escape cancels either kind of delay through the active turn.

Authentication failures, refusals, output limits, invalid tool payloads and
storage failures do not qualify. Summary jobs and [context rejection](#selecting-a-cut)
have separate handling. HTTP headers alone do not confirm recovery. The
first nonblank text or reasoning, or a successful completion, does.
The saved outcome identifies exhausted retries. Display and export keep
the full error and advice. When supplied, `modelContent` gives requests,
estimates and summaries a separate account of the event.

Before output, reconnecting preserves the request. After a partial response,
received text/reasoning stays on disk and a `provider_recovery` custom message
asks the same model to continue from saved context. Unfinished calls and partial
reasoning metadata are not replayed. Completed tool results are preserved.
This is a new generation, so repeated prose or a model requesting an action
again remains possible. The harness itself never re-executes old tool calls.
Reported usage from failed attempts remains in accounting. This policy follows
[OpenRouter's HTTP and mid-stream error format](https://openrouter.ai/docs/api_reference/streaming#handling-errors-during-streaming).

### Repetition

Detection checks answer and reasoning separately at fixed byte positions.
Text needs at least six contiguous copies covering 2,048 bytes with a
pattern up to 1,024 bytes. Tool detection compares eight copies of a cycle
of one to four calls, including arguments and results. A changed outcome
breaks the cycle. Argument normalization affects comparison only.
Legitimate polling can match. Warn at most once per turn without stopping
execution, changing the request or marking the answer partial.

## Cache and accounting

### Request reuse

Ordinary requests carry a stable `session_id` for routing. The saved
orientation, single system message, unchanged tool declarations and faithful
replay let a provider reuse earlier input. Mode notices extend history.
Branching, compaction, instruction selection and reasoning settings can
change it. Arken sends no `cache_control` markers. Reuse depends on the
[provider and model](https://openrouter.ai/docs/guides/best-practices/prompt-caching).
Only returned usage measures a hit.

[Cache diagnostics](../agent/cache_trace.go) compare the exact encoded
messages through the end of the previous request on the active branch,
along with tools and settings. `rawResponse.cache_trace` stores 128-bit
SHA-256 fingerprints, byte count and, where comparable, the previous
entry ID and `prefix` result. A failure can leave the trace on an outcome
or retry accounting entry. Summaries and cost lookups are skipped. The
first request without a comparable predecessor establishes a baseline.

`same` means the previous messages, tools and settings survived unchanged.
A Discuss toggle alone preserves them. Otherwise the result names the
changed parts. Fingerprints stay local. Neither a matching prefix nor
reported routing metadata identifies the provider cache that served the
request.

### Usage and cost

[Usage](../agent/usage.go) includes failed calls and summaries across all
branches. Accounting entries never select a branch. Cache reads are part
of input. Fresh input is `max(input - cache_read, 0)`. Cache writes are
reported separately without adding them again to context size. Changing
models or compacting invalidates context measurements while preserving spend.

An absent or null cache measurement is unknown. A reported zero is a miss.
Older logs that synthesized zero cannot distinguish those cases. `:tokens`
reports the unmeasured count and computes the ratio over measured calls.
The turn percentage requires measurements for all qualifying calls. Early
failures without output, generation ID or usage are excluded. Summaries
count separately in session accounting. Reserve 100% for positive input
with every token reported cached.

The footer shows the turn cost followed by the session total. Both update
after each saved response, including retries and automatic summaries.
An approval dialog leaves the amounts visible when space permits. Arken
does not estimate the cost of a streaming response. The turn amount stays
visible until the next turn starts and clears on resume. A missing charge
for the turn adds an amber `(incomplete)` marker.

Arken counts each response once by entry ID. A missing cost remains unresolved. A
[background worker](../agent/cost_recovery.go) looks up missing charges
by generation ID on completion and resume. Lookups have a ten-second
deadline and up to six attempts with backoff. They survive turn cancellation
and stop on shutdown. Unresolved charges can be retried on later turns.
Without an ID they remain unknown.

A late charge appends a cost-only `provider_usage` record for its original
entry. It cannot change context or duplicate usage. An accounting write
failure blocks further work in that session. The last turn’s displayed cost
uses its own response IDs, including retries and automatic summaries. An
older recovery changes only the session total.

### Model catalogue

The catalogue is fresh for one hour and per-model context windows for
seven days. Writes use exclusive temporary files. A successful refresh
defines availability. After failure the picker can fall back to stale data
and configured models. `CachedModelInfo` serves the picker, footer and
request capability checks offline, so stale reasoning metadata may apply
until refresh. Configuration alone determines trust.

The picker, context checks, reasoning and vision share one in-memory
catalogue. If saving fails, the picker reports the error and the process
keeps the refreshed data. Another process can replace the cache on disk
and refresh this snapshot. Estimated windows stay out of the catalogue.

Context checks use the authenticated catalogue even
on the first piped request. If a lookup fails or the model is missing,
reuse a stale window or a temporary estimate for one minute before retrying.
Cancellation permits an immediate retry.

## Interface

The TUI presents one conversation column with a prompt and a compact
footer. Keep the existing visual design in [tui/styles.go](../tui/styles.go).
The [user guide](USAGE.md#terminal-controls) covers interactions. These
are the state and rendering constraints behind them.

### Rendering, selection and navigation

- After each update or rejoin, check for active work and buffered events.
  Keep at most one event reader and one animation timer. Pickers can pause
  animation while events continue. Retire the reader on screen replacement.
- Match session events and rendered blocks by identity. The screen derives
  its transcript from active context. A full export uses the chronological
  branch. `:copy turn` uses execution identity to include the original task,
  steering messages and reply parts.
- Cache layout by source revision, width and style. Rerender changed Markdown
  blocks in full because later reference definitions can affect earlier rows.
  A single background worker handles expensive rendering from owned snapshots.
  Reject stale branch, width and fold results. Height changes can reuse rows.
  See [local Glamour changes](../third_party/glamour/PATCHES.md).
- Selection, hit testing, folding, search and copy share the same cell map.
  A drag freezes the layout while streaming continues. Preserve complete
  graphemes, source spaces and authored breaks. Exclude ANSI, UI decoration
  and soft wraps. A failed copy retains the selection. Only a click released
  on the same HTTP(S) link opens it.
- Scrolling up pauses following. Reflow preserves a reading anchor. Held
  selections and searches suppress jumps on completion. Otherwise use the
  configured completion behaviour. Fold choices survive settlement and
  resizing. Tool results stay literal and control-escaped.
- Keep the selected row and controls visible on resize. The branch picker
  marks the interrupted step using `TargetID` and provides a selectable
  cancellation row when no reply was saved. Earlier completed steps and
  provider errors must not acquire that marker. Unreadable history reports
  an error. Backing out of navigation preserves the draft.

### Input and identity

The prompt grows to six visible rows. Beyond 4,096 characters the clickable
`[...]` opens the full editor. The preview follows the cursor while copying
and sending use the entire draft. Popup edits are applied without sending
or discarded independently.

The prompt, popup and queue share the same editor. CRLF counts as one
newline. Tabs occupy four spaces on screen and remain tabs when copied or
sent. Cursor movement and single-character deletion respect grapheme
boundaries. At a line boundary, deleting a word across the boundary removes
only the newline. Reject insertions beyond 10,000 logical lines without
truncating the existing text. Soft wraps do not count. The
[Ultraviolet patch](../third_party/ultraviolet/PATCHES.md) preserves a
literal `�` in typed and pasted text.

Clipboard capture is bounded to five seconds. Accept one valid path on a
single line up to 4 KiB or up to 5 MiB of PNG data. Confirm the name for
raw pixels, disambiguate collisions and use the accepted name in the model
caption. Invalid input must not echo clipboard contents or alter the draft.

The model picker uses the five most recently used available models first,
then configured models and the remaining catalogue without duplicates.
Recency spans branches. Wait for catalogue resolution before confirmation.
Use the same resolved model identity in the picker, switch notice and footer.
Disambiguate collisions and preserve the identity of routers such as
`openrouter/free`. A tier label alone cannot identify the model.

Session titles collapse whitespace to one line and at most 50 runes.
Resume prefers the saved title, then labels or first-prompt text from the
chronological branch. Automatic naming skips busy sessions. A failed rename
must leave the unsent draft available.

### Steering queued input

Opening the queue does not pause work. Actions use message IDs so promotion
cannot redirect an edit or deletion to another prompt. Editing holds that
message in place while earlier messages continue. Preserve exact Unicode,
attachments and the unsent main draft. Releasing a held head can resume
promotion only after the previous turn settles.

Check the submitted model before saving any prompt. If another window
changed it, refresh the model and trust display and hold the prompt for
review. Later prompts wait behind it. Check again when arming steering
and before injection.

Only the head can steer. Append it after all results in the next tool batch
and before the next ordinary request. It belongs to the same execution turn
for cancellation, accounting and compaction. No extra request is introduced.
If the turn ends first, the mark expires and normal scheduling resumes.
A failed save blocks promotion and retains the queued text and snapshots.

### Feedback and safety

A narrow footer sheds folder, effort and model detail before spend. Preserve
recognisable model identity, busy state, Discuss and trust. YOLO uses a
static asterisk beside the model. Keep click targets fixed as hover help
changes. Show the effective effort only when supported. Displaying reasoning
and selecting an effort are independent.

Routine hints expire after four seconds or interaction. A stale timer must
never clear a newer hint, even with identical text. Progress belongs to the
turn. Errors and warnings stay until dismissed or replaced. Approval dialogs
have no expiry.

Desktop notifications carry fixed status text. Ordinary completion or
failure can notify when unfocused. Assume focus until the terminal reports
otherwise. A repetition warning may notify even while focused. Respect the
notification setting and keep cancellation, maintenance and piped runs quiet.

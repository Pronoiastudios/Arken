# Using Arken

## Build on Linux

Use Go 1.27 or newer with a C compiler and cgo enabled. Run the commands
from the repository root. Go downloads missing dependencies on the first build.
Install Bash and Bubblewrap (`bwrap`) for shell commands. The PDF worker
also needs Bubblewrap.

```sh
go build -trimpath -buildvcs=false -o arken .
./arken --paths
```

## First run

1. Look for `config` in the output of `./arken --paths`. By default it is
   `~/.config/arken`. Create the directory if needed. If you already have
   a `config.toml` there, edit it and keep your existing settings. Otherwise,
   copy [config.toml.example](../config.toml.example) there as `config.toml`.
2. Set `default_model` to an OpenRouter model ID. Arken needs this setting
   even if you pick a model each time. The example uses `openrouter/free`,
   which routes requests to a model. Choose a specific model ID if you want
   the same model each time.
3. Edit `protected_paths` before saving a key. Replace the sample paths
   with absolute paths on your machine, include the configuration directory
   and remove the leading `#`. **The list starts empty.** Arken can read
   unprotected files without asking, including in Discuss mode. The working
   folder you choose does not limit those reads.
4. Run `./arken` in a terminal. If you have not supplied a key, Arken asks
   for one and saves it in your user configuration. To keep the key out of
   that file, set `OPENROUTER_API_KEY` before launch or use the optional
   [Linux credential service](CREDENTIAL-SERVICE.md).

Arken sends your messages, selected instructions, attachments and tool results
to the model through OpenRouter. Plain web searches send queries to your
configured [SearXNG instance](SEARXNG.md) and its search engines without
asking for approval. You can use Arken without search. To enable it, follow
the [SearXNG setup guide](SEARXNG.md) and [check the connection](SEARXNG.md#check-the-connection)
before trying a search in Arken.

## Terminal controls

Choose **New** to pick a folder and model. **Resume** opens a searchable list
of saved conversations. In a conversation, `Ctrl+N` starts the same selection
process with the current folder and model preselected. Use `:model` to switch
models in the current conversation.

These shortcuts apply at the main prompt. Pickers and dialogs have their own
controls.

| Key | |
| --- | --- |
| `Enter` | send; messages sent while busy wait in one queue |
| `Ctrl+Enter` | toggle sending the next queued message after the next batch of tool calls |
| `Tab` | toggle discuss mode while idle |
| `Escape` | dismiss a dialog or selection, then cancel active work or clear an idle draft |
| `Ctrl+Escape` | **drop the next queued message** |
| `Ctrl+Q` | quit |
| `Ctrl+S` | open the resume picker |
| `Ctrl+B` | choose a branch point |
| `F2` | open the full editor when a long draft shows a preview |
| `Ctrl+C` | copy the selected conversation text, or your draft when nothing is selected |
| `Ctrl+V` | paste text |
| `Ctrl+Shift+V` | attach an image from the clipboard |
| `PgUp` / `PgDn` | read long commands and proposed file changes inside a permission dialog |
| `End` | release a held selection and return to the latest bottom |
| `@` | pick a file path at a word boundary |

Type `:` to browse commands. Type more letters to filter the list, use
Up/Down to select a command and press Enter to run it. A space after a
command shows its usage. Escape closes suggestions and keeps your text.
**`:q` quits Arken.** Use `:queue` to review waiting messages.

### Editing and attachments

The file finder shows files in the session folder first and keeps searching
subfolders as you type. Filter by any part of the path. Use the arrows,
mouse wheel, PgUp/PgDn or Home/End to move. Enter or Tab inserts the path.

Click a web link in a reply to open it in your default browser. Drag across
text to select it. Hold the pointer above or below the transcript to scroll
while selecting. Double-click a word or triple-click a line to select it
across wraps. Press Ctrl+C to copy or Esc to clear the selection.

Use `:img <path>` to attach a PNG, JPEG, WebP or GIF up to 5 MiB. Use
`:imgs` to review pending images or `:imgs clear` to remove them. Clipboard
images use `wl-paste` on Wayland or `xclip` on X11. If your terminal handles
`Ctrl+Shift+V` itself, use `:img` or change the terminal shortcut.

### Queued messages

Press Enter while a response is in progress to queue a message. Normally it
waits until the turn ends. To send it after the next batch of tool calls,
press `Ctrl+Enter`. Press again to restore normal timing. If the turn ends
first, the message stays in the queue for normal delivery.

Open `:queue` or click the queue count to inspect waiting messages. Select
one and press Enter to edit it or Delete to drop it. Canceling a turn leaves
the queue intact, so another message can start immediately.

### Discuss mode

At the main prompt, press `Tab` or run `:discuss` while Arken is idle.
Do the same again to switch back. If you ask the model to “suggest changes
without editing”, it can still try to edit a file. In Discuss mode Arken
blocks **Bash, Edit and Write**, even if you approved them earlier. You can
use [instruction files](#additional-instructions) in either mode.

Discuss still lets the model read and search unprotected files, inspect
images on supported models and send web searches without asking. A web
fetch needs [permission](#permissions) and can save a download in the cache
or attach an image to the conversation. Switching modes leaves existing
background commands running. Use `:jobs` to inspect or stop them.

To start new conversations in Discuss, put `start_in_discuss = true`
before the first model table in `config.toml` and restart Arken. Otherwise
new conversations start with all available tools. When you resume a branch,
Arken restores its saved mode.

Piped input always uses Discuss and also blocks web fetches. It leaves
the branch's saved interactive mode unchanged.

### Permissions

Arken can read files outside the working folder. The `protected_paths` list
in `config.toml` starts empty. Add absolute paths for files and folders you
want to keep out of reach of the tools. Tool results can go to the model
with the next request.

If a protected path doesn't exist yet, Arken hides its nearest existing
parent folder from shell commands. That hides other files in the folder
too. If this would hide your working folder, Arken refuses the command.
Check the spelling of the path or create the missing file or folder.

By default, Arken asks before running a command, editing or writing a file,
or fetching a web page. Use `PgUp` and `PgDn` to read the details, `↑` and
`↓` to choose, and `Enter` to confirm. **Deny** is selected initially.
`Esc` also denies the request. **Allow once** covers just this call.
The third option depends on the tool.

| Tool | What the third option allows |
| --- | --- |
| Edit or Write | Further calls to that particular tool across all unprotected paths for the session |
| Web fetch | Fetches from any allowed site for the session, including in Discuss |
| Bash | The pending command and **YOLO** for all tools |

**YOLO** skips approval prompts. An asterisk beside the model name shows
when it's on. Press `Ctrl+Y` to turn it off. Protected paths still apply.
A model in `trusted_models` can enable YOLO automatically outside Discuss.

Entering [Discuss](#discuss-mode) turns YOLO off. Switching back leaves it
off, but earlier Edit and Write approvals take effect again. Confirming
`:yolo` while in Discuss leaves Discuss and enables YOLO. Switching models
clears individual tool approvals.

## Preferences

Edit `config.toml` in the directory shown by `./arken --paths` and restart
Arken. Change existing entries in place. Put global settings before the first
`[models."…"]` heading. See [the example configuration](../config.toml.example)
for all configuration options, defaults and limits.

### Temperature and reasoning

**Leave `temperature` out for automatic behavior.** With no global or
per-model value, Arken omits the field from both conversation and summary
requests. The provider chooses the temperature. If you previously set a low
value and the model starts repeating itself, remove it in both places and
restart. The setting accepts numbers only. Zero is an explicit choice and
`"auto"` is invalid.

Use `:effort` to see the choices available for your model. To save a preference
for new conversations, replace the example ID with the exact model ID and
choose a supported level. This example keeps the provider default.

```toml
[models."provider/model-id"]
reasoning_effort = "default"
```

An explicit `:effort` choice overrides the file for that branch, including
after resume. Use `:effort default` for the provider default. Switching models
resets that choice to the new model's configured preference, if supported.
`:reason` changes only the visibility of reasoning in the transcript.

### Display and notifications

| Setting | Default | Other choices |
| --- | --- | --- |
| `thinking_display` | `"unfolded"` | `"folded"` or `"hidden"` |
| `tool_output_display` | `"compact"` | `"expanded"` |
| `completion_scroll` | `"bottom"` | `"preserve"` keeps your place if you scrolled up |
| `desktop_notifications` | `true` | `false` disables all desktop alerts |

Click the arrow beside reasoning or a tool call to expand or collapse that
block. For a failed web call, expand it to see the arguments and error.
Reopening a conversation restores your display preferences.

On Linux, `notify-send` can signal completion or failure when the terminal
reports it has lost focus. A possible repetition can trigger an alert even
while focused. The turn continues until it finishes or you cancel. Desktop
alerts omit conversation text. Canceled turns and piped runs stay quiet.

Set `default_working_directory` to an absolute path or a path starting with
`~/` to choose where the initial folder picker opens. A missing or protected
folder falls back to the launch directory.

## Additional instructions

Write your instructions in a plain UTF-8 text file. Any name works, including
`AGENTS.md`, `notes.txt` or simply `notes`. Arken doesn't automatically load `AGENTS.md` from a project
folder. Choose the file yourself. A single sentence will do.

> When I ask you to compare translations, quote both passages before commenting on them.

Arken appends the text to its [built-in system message](INSTRUCTIONS.md#the-default-system-message)
and sends it with each ordinary request. Only include text you're willing
to share with the model provider. What you type at the prompt stays a user
message. Neither kind of instruction changes [tool permissions](#permissions).

### Set a default file

1. Save your instructions in `my-instructions.md` in your home folder.
2. Open `config.toml` in the config directory shown by `./arken --paths`
   (normally `~/.config/arken`). Add or edit this line **before** the first
   `[models."…"]` heading.

   ```toml
   instructions_file = "~/my-instructions.md"
   ```

3. Restart Arken. This sets the default for new conversations and any
   existing ones without their own selection. Piped input always uses
   the startup settings.

Use an absolute path or one starting with `~/`. Choose a readable file
outside `protected_paths`. It must contain nonblank UTF-8 text, have no
NUL bytes and be at most 1 MiB. Arken checks the file at startup. If it
can't load the file, fix it or comment out the setting with `#` to remove
the default. Restart after editing the file or the setting.

### Add or swap files in a conversation

1. While Arken is idle, type `:instructions` and press `Enter`. Checked files
   are active. Use the arrow keys to move and `Space` to check or uncheck a
   file. **To swap files, uncheck the old one first.**
2. If the file you want isn't listed, select **+ Add file** and press
   `Enter`. Browse from the conversation folder or paste a full path.
   Press `←` to go up a folder. On a file, `Tab` opens a preview and `Esc`
   takes you back. Press `Enter` to add the file and check it.
3. Back in the list, press `Ctrl+S` to apply. If the conversation already
   has messages, changing instructions can invalidate the prompt cache and
   make the next request cost more. Press `Enter` to confirm or `Esc` to
   cancel.

Leave several files checked to append them in the order shown, separated
by blank lines. Uncheck everything and apply to use only the built-in
message, even if you have a default. The picker accepts nonblank, readable
UTF-8 text files outside protected paths, up to 1 MiB combined.

Arken saves your selection for **all branches of this conversation**.
Other conversations can see the remembered filenames in the list, but
adding one here doesn't turn it on elsewhere or change `config.toml`.
If a file in your saved selection changes or goes missing between runs,
Arken pauses before sending your next message. Open `:instructions` to
review the new text or uncheck the file, then apply again.

Read the [system message and the paragraph that changes for piped input](INSTRUCTIONS.md#the-default-system-message).
See [how Arken builds a request](DESIGN.md#prompt-and-authority) and
[where it records the selection](STORAGE.md#configuration-and-prompts).

## Background jobs

A Bash command can keep running while the model works. A cyan `&2` in the
footer means two jobs are active. Click the count or type `:jobs` to see
jobs across all conversations in this running copy of Arken.

Press Enter for output. Press `s` to stop the selected job or type
`:jobs stop <id>` at the prompt. To stop all running jobs, press `A` in
the list or type `:jobs all`, then confirm with Enter. Escape cancels the
confirmation. Canceling a turn leaves background jobs running. Quitting
Arken stops them.

## Optional Kitty launcher

To install the desktop launcher and bundled icon for your user:

```sh
python3 scripts/install_desktop.py
```

The launcher opens this checkout's binary in Kitty with the application ID
`arken`, allowing desktop menus and panels to associate the window with
`arken.desktop` and its icon. The original transparent PNG is in
`assets/arken.png`; installation copies it unchanged into the user's icon search
path. It respects `XDG_DATA_HOME` (default `~/.local/share`). Run the installer
again if you move the checkout. Starting `arken` inside an existing terminal
keeps that terminal's application identity.

The desktop launcher sets **Ctrl+V** to paste text and **Ctrl+Shift+V** to
attach a clipboard image, with a naming prompt before attachment. These Kitty
mappings apply only to the launched Arken terminal. When starting Arken inside
an existing terminal, configure that terminal to pass Ctrl+Shift+V to the app
if it normally uses the shortcut for text paste.

## Further reading

- [Settings, session storage and backups](STORAGE.md)
- [Design and behavior](DESIGN.md)
- [Contributing](../CONTRIBUTING.md), [AGENTS.md](../AGENTS.md) and [fork naming](../NAMING.md)

## Licence

Copyright (C) 2026 pronoia and contributors.

Except for separately licensed third-party material, this repository is licensed
under the GNU Affero General Public License, version 3 only
(`AGPL-3.0-only`). See [LICENSE](../LICENSE) for the full terms, including the
disclaimer of warranty. Distributed forks retain the applicable licence and
source-sharing obligations.

Third-party material keeps its own copyright notices and licence terms. See
[THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md), including the retained MIT
licences for the local Glamour and Ultraviolet forks and the AGPL terms for
the PDF reader.

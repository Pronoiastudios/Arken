# Where Arken keeps things

Run `arken --paths` to see your storage locations without opening sessions,
reading your key, creating directories or contacting a provider. By default
Arken uses the [Linux XDG layout](https://specifications.freedesktop.org/basedir/latest/).
Choosing a working folder for a conversation leaves these paths alone.

| What | Default location | Environment override |
| --- | --- | --- |
| Settings | `~/.config/arken/` | `XDG_CONFIG_HOME` |
| Conversations and their attachment snapshots | `~/.local/share/arken/sessions/` | `XDG_DATA_HOME` |
| Rebuildable model catalogue | `~/.cache/arken/models-cache.json` | `XDG_CACHE_HOME` |
| Web downloads | `~/.cache/arken/web/` | `XDG_CACHE_HOME` |

Each XDG variable names a base directory. Arken adds `arken/`. Use absolute
paths. Arken ignores empty or relative values and does not expand a literal
`~`. Defaults require an absolute `HOME`. Changing a variable selects a
different location without moving or combining files.

New application directories use mode `0700` and new private files use `0600`.
Existing permissions stay as they are. Arken does not automatically add
any of these locations to `protected_paths`. See [first run](USAGE.md#first-run)
before saving a key.

## Portable storage

Setting `ARKEN_HOME` puts configuration, data and caches in **one directory**
and disables system configuration lookup. Relative values resolve against
the launch folder. Using an absolute path keeps the same store across launches.

| Keep | Rebuildable |
| --- | --- |
| `config.toml`, the whole `sessions/` directory and any instruction files you put there | `models-cache.json` and `webcache/` |

**Never clear the entire portable root as a cache.** In portable mode
`--paths` reports the same directory for configuration, data and cache.

## Configuration and prompts

Outside portable mode Arken looks for `config.toml` in the user configuration
directory first, then in the absolute entries of `XDG_CONFIG_DIRS` in order,
adding `arken/` to each. An empty or unset list defaults to `/etc/xdg`.
Arken uses the first readable regular file without merging settings. Invalid
TOML stops startup. Saving a key when system defaults are active creates a
private user copy and leaves the system file alone.

The built-in prompt is part of the executable. Arken only loads additional
system instructions from files you [explicitly select](USAGE.md#additional-instructions).
The default path lives in `config.toml`. The picker saves remembered paths
in `sessions/instructions.json`. A conversation’s header stores its own
selection as ordered absolute paths and a digest of the combined additions.
An absent selection inherits the default. An empty selection uses only
the built-in prompt.

Forgetting a path in the picker leaves the original file and other
conversations intact. If the shared list is unreadable, Arken warns and
leaves it untouched. You can still change the selection for the current
conversation.

## Keeping and clearing files

- **Back up** the configuration and the entire data directory, including
  attachment folders. Back up your chosen instruction files separately.
  The selection record cannot recreate their text. Arken never automatically
  evicts sessions or attachments based on age or size.
- **Restore** attachments at their original paths. Existing sessions can
  contain absolute paths, so keep the old paths accessible if you move a
  store. Review moved or changed instruction files with `:instructions`.
- **Clear caches** with Arken closed. Remove only the model catalogue and
  web cache if storage locations overlap. You may need to refresh the
  catalogue before model selection works offline again.

Copy downloads you want to keep into your own document folder. Web
downloads share a 200 MiB disk budget. After a save Arken evicts older
downloads, keeps the newest file and clears download temporary files older
than an hour. In-memory search and fetch caches disappear on exit.

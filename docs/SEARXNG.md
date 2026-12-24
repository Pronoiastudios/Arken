# SearXNG for Arken

Arken uses SearXNG to search the web and list available sources. It can fetch
a known public URL without SearXNG. Search queries go to the configured
instance and can reach external search engines without a permission prompt.

- **Already running SearXNG?** [Enable JSON](#enable-json-on-an-existing-instance),
  then [connect Arken](#connect-arken).
- **Starting from scratch?** The [local Docker setup](#start-a-local-instance-with-docker)
  below enables JSON. For a native installation, follow the
  [SearXNG installation guide](https://docs.searxng.org/admin/installation.html)
  and return here to enable JSON.
- **Want the engine selection used in the examples?** See the
  [optional search profile](#optional-search-profile). Ordinary searches
  need only an instance with a working general category and JSON output.

## Start a local instance with Docker

This example uses Python 3 and a running Docker Engine 28 or newer on Linux.
It creates a dedicated directory outside the Arken checkout and publishes
port 8888 on the host's loopback address. If that port is in use, change
`8888` in both the Docker command and Arken's configuration. Keep the
container port at `8080`.

Run once to create settings with a fresh secret. The command stops if the
directory already exists. Keep the directory private. The container can
change ownership of files under its two mounted directories.

```sh
python3 - <<'SETUP'
from pathlib import Path
import secrets

root = Path.home() / "arken-searxng"
root.mkdir(mode=0o700)
(root / "config").mkdir()
(root / "data").mkdir()
(root / "config/settings.yml").write_text(
    "use_default_settings: true\n"
    "server:\n"
    f'  secret_key: "{secrets.token_hex(32)}"\n'
    "search:\n"
    "  formats: [html, json]\n"
)
SETUP
```

After that succeeds, start the container.

```sh
docker run --name arken-searxng --detach \
  --publish 127.0.0.1:8888:8080 \
  --volume "$HOME/arken-searxng/config:/etc/searxng" \
  --volume "$HOME/arken-searxng/data:/var/cache/searxng" \
  docker.io/searxng/searxng:latest
```

Use `docker stop arken-searxng` and `docker start arken-searxng` for later
runs. Check `docker logs arken-searxng` if startup fails. Continue with
[Connect Arken](#connect-arken). See the upstream
[container instructions](https://docs.searxng.org/admin/installation-docker.html)
and [Docker port publishing](https://docs.docker.com/engine/network/port-publishing/).

## Enable JSON on an existing instance

Back up the active [settings.yml](https://docs.searxng.org/admin/settings/settings.html)
first. Native installations often use `/etc/searxng/settings.yml`. In the
existing `search` section add `json` to the `formats` list. Keep any other
formats you use. If the section is absent, add it at the top level.

```yaml
search:
  formats: [html, json]
```

Keep the other settings, including the server secret. Restart the instance
using its service manager. For a system unit named `searxng.service`, run
`sudo systemctl restart searxng.service`. If startup fails, restore the backup
and restart again. See the [SearXNG Search API](https://docs.searxng.org/dev/search_api.html).

## Connect Arken

Edit these existing entries in `config.toml` before any model tables. Use the
base URL as seen from the machine running Arken. Arken adds the endpoint
paths itself. Restart Arken after saving.

```toml
searxng_url = "http://127.0.0.1:8888"
searxng_service = ""
web_search_categories = "general"
```

Leave `web_fetch_private = false`. The private network guard applies to page
fetches. It permits Arken to contact the configured search service. Leave
`searxng_service` empty for Docker and independently managed services. To
use `SEARXNG_URL` from the environment, clear or omit `searxng_url`.

For optional on-demand startup of a local systemd service, change `searxng_service` in Arken's configuration
to `"searxng.service"`. This requires permission to start and stop that
system unit. Arken checks the service before searching and tries to stop
it on exit if it started it. Keep the URL matched to the actual port.

### Check the connection

Run this from the same machine as Arken. Adjust `base` if needed. The first
request lists configured engines. The second sends a public sample query
to the general category. Neither request uses an OpenRouter key.

```sh
python3 - <<'CHECK'
import json
from urllib.request import urlopen

base = "http://127.0.0.1:8888"
try:
    with urlopen(base + "/config", timeout=5) as response:
        engines = json.load(response)["engines"]
    print("Configured engines:", len(engines))
    print("Enabled for general:", [e["name"] for e in engines
          if e.get("enabled") and "general" in e.get("categories", [])])
except (OSError, ValueError, KeyError, TypeError) as error:
    print("Discovery failed:", error)

try:
    url = base + "/search?q=searxng&format=json&categories=general&pageno=1"
    with urlopen(url, timeout=150) as response:
        page = json.load(response)
    print("Results:", len(page["results"]))
    print("Engine errors:", page.get("unresponsive_engines", []))
except (OSError, ValueError, KeyError, TypeError) as error:
    raise SystemExit(f"Search failed: {error}")
CHECK
```

Look for at least one enabled general engine and a nonzero result count.
The 150 seconds here limits only this diagnostic. Arken has no default
overall search deadline.

| Symptom | What to check |
| --- | --- |
| Connection refused | Check the service, host and port. Wait for startup before retrying. |
| HTTP 403 on search | Confirm `json` is enabled in the active file and the service restarted. Check proxy and limiter rules if it persists. |
| HTML or a login page | Check the base URL and proxy. Arken expects JSON from `/search` and `/config`. |
| Discovery fails | Arken needs a nonempty `engines` list from `/config` within five seconds. Test `/search` separately if only discovery fails. |
| Zero results or engine errors | Check the enabled engines, category, connectivity and rate limits. A working endpoint can still return no hits. |

To check through Arken during a conversation, ask the model to list the
configured web sources, then search for a public topic. The examples below
show arguments to the model's `web` tool. You can ask in ordinary language.

## Optional search profile

The [bundled profile](../config/searxng-harness.yml) was prepared for
SearXNG `2026.12.16+8394d4f5b`. It adds specialist categories and selects
specific engines. See [installation and rollback](#installation-and-rollback)
for the supported native systemd layout. The installer cannot install
SearXNG itself or configure the Docker example. Other versions may provide
different adapters. Check `/config` after updates.

## Choosing sources

Call `{"discover":true}` to read the current source list without sending
a search. This also works with piped input. It leaves the latest result
references intact. The list describes configuration, not current health.

The example configuration uses `general`. Specifying `categories` replaces
that default.
Specifying `engines` overrides both. Arken omits categories for a targeted
request because SearXNG combines the two lists. Copy category and engine names
from discovery, including the capitalization of custom categories.
This version of SearXNG can fall back to its defaults when it recognizes none
of the names.

These sources come from the optional profile. A stock installation will differ.

| Category | Sources | Useful for |
| --- | --- | --- |
| `general` | Yahoo, Brave, Yandex | Web pages, official sites, documentation |
| `books` | Internet Archive | Scanned editions by title or creator. Check the item for access restrictions. |
| `texts` | Wikisource, Wikiquote | Source texts and quotation leads. Select the language and verify quotations in the work. |
| `science` | Crossref, OpenAlex, Semantic Scholar, Google Scholar | Papers across disciplines, including history and literature |
| `reference` | Encyclosearch | Encyclopedia articles |
| `news` | Bing News | News coverage |
| `images` | Bing Images, Openverse, Wikimedia Commons | Source pages, images and previews |
| `art` | Art Institute of Chicago, Flickr | Museum works and photographs |
| `files` | Zenodo | Records with downloadable research material and datasets |
| `map` | Photon, Apple Maps | Place names, coordinates and addresses |
| `videos` | YouTube, Dailymotion | Video pages and player links |
| `music` | SoundCloud | Recordings and playlists |
| `dictionaries` | Wiktionary | Entries in the selected language |
| `it` | Stack Overflow, GitHub | Technical questions and repositories |
| `repos` | GitHub | Repository metadata, sorted by stars |

Twelve more engines accept explicit requests. Use `mwmbl`, `google` or
`duckduckgo` for alternative web indexes, `openlibrary` for catalog records,
`arxiv` for preprints, `europepmc` for biomedical papers and `hackernews` for
discussion. Other choices include `unsplash`, `bandcamp`, `wikicommons.files`,
`wikicommons.videos` and `wikicommons.audio`. A disabled engine stays available by name. Availability varies.

Examples of Arken `web` calls

```json
{"query":"De expugnatione Lyxbonensi","categories":"books"}
{"query":"Fernando Pessoa","categories":"texts","language":"pt"}
{"query":"Nietzsche eternal recurrence","categories":"science"}
{"query":"printing press","categories":"reference"}
{"query":"Lisbon earthquake 1755","categories":"images"}
{"query":"Lisbon","categories":"map"}
{"query":"saudade","categories":"dictionaries","language":"pt"}
{"query":"Lisbon","categories":"files"}
{"query":"Bach","engines":"wikicommons.audio"}
{"query":"10 km to m"}
{"query":"site:go.dev context cancellation"}
{"query":"bubbletea","engines":"github"}
{"query":"sleep memory consolidation","engines":"europepmc"}
```

Search the Archive with a title or author alone. Adding words like "online
text" can exclude the edition. The profile uses SearXNG's JSON engine to
search title or creator within Archive text records. It returns item pages.
Search general web pages for indexed issues and discussions on `site:github.com`.

For image collections, try a short subject first.
For one collection, set `engines` explicitly.

```json
{"query":"Rouen","engines":"wikicommons.images"}
{"query":"Rouen au temps de Jeanne d'Arc","categories":"books"}
```

Searches submitted together keep a result's URL, title, source names and links
when it recurs. A repeated snippet for the same result is marked once it has
already appeared in that group. A changed snippet is printed. A later model
response starts a new group, even when it uses cached results.

Some Brave results lead to a confirmation page. In a
mixed search, direct links come first. Use `engines: "brave"` to see Brave's
own ordering. Fetching a confirmation page can reveal the destination link.
Following that link is a separate fetch.

## Following a result

Searches return text and links. The main reference opens the source page.
When supplied, separate references point to an image, preview, downloadable
file, audio or player. Copy the complete ID from the latest search. The IDs
below are illustrative.

```json
{"fetch_ref":"sabc-r1.preview"}
{"fetch_ref":"sabc-r1.image"}
{"fetch_ref":"sabc-r2.file","save":true}
```

For a Wikimedia Commons file page, set `license` to true with its main
reference or page URL. The approved request goes to the
[Commons imageinfo API](https://www.mediawiki.org/wiki/API:Imageinfo).
It returns the reported terms, artist and credit where supplied. Use the
file page for the full record. Commons includes works with different licenses.
Search alone makes no metadata request to Commons beyond the selected engines.

```json
{"fetch_ref":"sabc-r1","license":true}
{"url":"https://commons.wikimedia.org/wiki/File:Vigiles_du_roi_Charles_VII_63.jpg","license":true}
```

An approved image fetch saves the image in the web cache. If the current
model has confirmed image input, Arken also attaches a session snapshot.
Arken checks support again when replaying it after a model switch.
PNG, JPEG, WebP and GIF are supported up to 5 MiB. For larger originals,
use a preview or request a save only. A text-only model can work with the
source, captions and metadata. No images are attached merely by searching.

Set `save` to true with a URL or reference to save up to 50 MiB without
parsing or attaching the file. The PDF size setting still applies to PDFs.
The permission dialog shows the resolved address. A page URL saves the
page itself. To save a file from a repository record, find its actual
download link first. Files in the web cache can be evicted. Copy anything
worth keeping to a permanent location before relying on it. Unknown formats
get a neutral `.bin` extension. Media discovery does not transcribe audio
or play video. Piped sessions cannot fetch or save.

Answers and infoboxes appear alongside regular hits, including when there are
no hits. Ordinary searches can send calculator queries to web engines.

## What reaches the model

Search results retain supplied authors,
publication details, DOI, ISBN, and links to PDF or HTML full text. Arken does
not invent missing fields. Where an alternate link exists, it gets a reference
such as `sabc-r1.pdf`, usable with `{"fetch_ref":"sabc-r1.pdf"}`. These references belong
to the latest search. The displayed URLs remain usable later. Fetching still
uses the normal approval flow.

Fetched publisher pages retain citation metadata and PDF links from their HTML
headers even when the readable article is selected from the body. A fetched PDF
with embedded text begins with “Extracted PDF text follows” and includes that
text directly. A failed extraction clearly reports that no text was extracted,
with the saved-file location and failure reason.

Use `"refresh":true` with a search or fetch to bypass its cache. Engine errors
include supplied reasons, helping distinguish throttling or CAPTCHA failures
from an empty result. The model receives one compact `web` tool definition in
each provider request, with Arken-specific argument rules and no general
SearXNG lesson. When a search has no usable hits and reports engine failures, Arken
checks the same instance’s `/config` for alternative names without sending
the query. The hint is best effort. It does not test engine health or retry
against another source. Partial hits still include engine warnings.

Field handling follows the installed engine output and the official
[SearXNG paper result schema](https://docs.searxng.org/dev/result_types/main/paper.html)
and [publisher citation metadata guidance](https://scholar.google.com/intl/en/scholar/inclusion.html).

## Slow connections and cancellation

Arken has no default search or download deadline. SearXNG can keep working
after a client disconnects. The optional profile limits upstream engine
requests to 120 seconds, with a 300-second ceiling for explicit overrides.
HTTP/2 and connection reuse are enabled. The pool holds 24 connections per
SearXNG network client.

In this profile, existing engine cooldowns remain intact. SearXNG waits for the slowest
selected engine. A stalled engine can delay results even if another engine
answered immediately. Valkey and Redis are disabled on this loopback service.

## Installation and rollback

**Only for the optional native profile.** Skip this for Docker.
The installer replaces the engine list and category tabs. Back up any custom
engine settings before applying it.

The profile binds to loopback and disables the limiter, Valkey and Redis. Use it only on a dedicated
local instance. Review the [installer](../scripts/configure_searxng.py) and
profile first. The installer expects system Python with PyYAML, systemd,
a `searxng` user, settings at `/etc/searxng/settings.yml` and Python at
`/var/lib/searxng/venv/bin/python`. Run from the repository root.

```sh
sudo /usr/bin/python scripts/configure_searxng.py
```

The installer preserves the existing server secret and port,
validates the merged configuration using the installed SearXNG engine loader,
then saves the original bytes and metadata to a timestamped backup beside
`/etc/searxng/settings.yml`. It restarts `searxng.service` and checks its live
engine list and timeouts. Failed startup verification restores the original
configuration and restarts the service again. The service stays on localhost.
No API credentials are printed or stored in this repository.

For a later manual rollback, restore the named `settings.yml.before-arken-*`
backup printed by the installer to `/etc/searxng/settings.yml` with its owner
and permissions preserved, then restart `searxng.service`.

## Verify the optional profile

This optional check assumes the specialist engines above, including the
custom Internet Archive search. A stock instance can pass the basic checks
and fail this one. From the repository root, run it against the active
service. It sends sample queries to public search engines.

```sh
PATH="$PWD:$PATH" python3 scripts/searxng_probe.py --url http://127.0.0.1:8888
```

It uses a local synthetic model provider and the real SearXNG service. It
checks official documentation, scholarly results, Crossref-only routing even
with a different default category, Archive book discovery and preservation of results in a synthetic
session. It reports partial responses separately from missing hits. Availability, throttling, and
result quality can change independently of Arken. Installer validation checks
the local service configuration separately.

Configuration semantics were checked against the installed source and the
official [settings merge rules](https://docs.searxng.org/admin/settings/settings.html),
[engine settings](https://docs.searxng.org/admin/settings/settings_engines.html), and
[outgoing request settings](https://docs.searxng.org/admin/settings/settings_outgoing.html).

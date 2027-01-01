# CLI Reference

The `vidveil-cli` command-line client provides a powerful interface for searching videos and managing your VidVeil server connection.

## Installation

The CLI client is built alongside the server. Download the artifact for your OS and architecture from [Releases](https://github.com/apimgr/vidveil/releases/latest):

| Platform | CLI artifact |
|---|---|
| Linux amd64 | `vidveil-cli-linux-amd64` |
| Linux arm64 | `vidveil-cli-linux-arm64` |
| macOS amd64 | `vidveil-cli-darwin-amd64` |
| macOS arm64 | `vidveil-cli-darwin-arm64` |
| Windows amd64 | `vidveil-cli-windows-amd64.exe` |
| Windows arm64 | `vidveil-cli-windows-arm64.exe` |
| FreeBSD amd64 | `vidveil-cli-freebsd-amd64` |
| FreeBSD arm64 | `vidveil-cli-freebsd-arm64` |

Or build from source:

```bash
make build  # Builds debug server and CLI binaries for all 8 OS/architecture pairs
```

## Quick Start

```bash
# Launch the detected interactive interface (first run shows setup wizard)
vidveil-cli

# Quick search
vidveil-cli "search term"

# Explicit search command
vidveil-cli search "amateur"
```

Recognized command names take precedence over bare search terms. An unmatched
first word is treated as search input; use `-- <term>` when the search term
itself matches a command name, for example `vidveil-cli -- engines`.

## Automatic Mode Detection

The CLI automatically selects the appropriate interface:

| Condition | Mode |
|-----------|------|
| Local display + GUI-enabled build + no command | Native GUI |
| Interactive terminal + no command, when GUI is unavailable | TUI (interactive) |
| No command, no usable GUI, and no interactive terminal | Headless usage error |
| Command provided | CLI output; plain text when output is redirected |
| First run without server configured in an interactive terminal | Setup wizard |

The default client is a static build without the `gui` build tag; it opens the
TUI when launched in an interactive terminal. The optional desktop client is
built with `-tags gui` for Linux, macOS, or Windows and depends on the platform
graphics loader. BSD uses the TUI/CLI build.

## Global Flags

| Flag | Description |
|------|-------------|
| `--shell <command>` | Shell integration: `completions`, `init`, or `--help` |
| `--config <file\|path>` | Config file name or path. Bare names resolve inside the platform config directory and default to `.yml`. |
| `--server <url>` | Server address for this run; when omitted, the CLI checks configured candidates, including the embedded official site |
| `--token <token>` | API token for authentication |
| `--token-file <path>` | Read token from file |
| `--format <format>` | Output format: `table`, `json`, or `plain` (default: `table`) |
| `--color <mode>` | Color output: `auto` (default), `on`, or `off`; shared truthy/falsy values are also accepted |
| `--debug` | Enable debug output |
| `--lang <code>` | Language tag (e.g. `en`, `de-DE`) sent as the `Accept-Language` request header. Values containing anything other than letters, digits, `-`, or `_` are ignored |
| `--update [check|yes]` | Check for or install the CLI update published by the configured server. With no subcommand, performs `yes`. |
| `-h, --help` | Show help |
| `-v, --version` | Show version |

`--update check` checks for an update without installing it. `--update yes`
downloads the matching CLI binary from the configured server, verifies its
SHA-256 checksum, replaces the installed binary, and re-executes it. The CLI
follows the update channel served by its configured server; it has no
client-side channel setting. `--update branch` is a server-binary operation
and is rejected by the CLI.

With a configured server, the CLI checks for updates before normal commands.
Interactive runs ask before installing; non-interactive runs install silently
only when `update.auto_install` is enabled. If a server advertises a minimum CLI
version through autodiscover, clients below that minimum stop before making
normal API requests and must be updated explicitly.

The CLI config file supports:

```yaml
update:
  auto: false
```

`server.retry` is the number of retries after the first attempt for idempotent
requests that fail with a typed network error or HTTP 408, 429, 502, 503, or
504. `server.retry_delay` is the exponential backoff base; each computed wait
is capped at 30 seconds and uses uniform jitter from half to the full value.
`Retry-After` seconds or an HTTP date replaces that wait. If the wait would
cross the request deadline, the client returns the last failure immediately.
Other HTTP statuses, including 500, are final. Non-idempotent `POST` requests
are never retried. Autodiscovery supplies public server
metadata and CLI release information; the client keeps its connection
settings in this file.

The server selects the update channel and publishes available CLI versions
through `/api/autodiscover`. The server distributes operator-provisioned
release files from `/api/v1/cli/binaries/{filename}`; it does not download or
build CLI binaries itself.

## Configuration Environment Variables

| Variable | Description |
|----------|-------------|
| `VIDVEIL_SERVER_URL` | Preferred server URL; checked with `/api/autodiscover` before use |
| `DOMAIN` | Server hostname or full URL when `VIDVEIL_SERVER_URL` is unset |
| `PORT` | Port for `DOMAIN`; ignored when `DOMAIN` is empty or a full URL |
| `VIDVEIL_SERVER_TIMEOUT` | Request timeout in seconds |
| `VIDVEIL_TOKEN` | API token; never saved to `cli.yml` |
| `TOKEN` | API token fallback when `VIDVEIL_TOKEN` is unset; never saved to `cli.yml` |
| `VIDVEIL_OUTPUT_FORMAT` | Output format |
| `VIDVEIL_OUTPUT_COLOR` | `auto` or a truthy/falsey value |
| `VIDVEIL_OUTPUT_EMOJI` | Truthy/falsey value; unset for automatic behavior |
| `VIDVEIL_DEBUG` | Enable debug output |

These are the complete environment variable names that configure the client. There are no additional configuration aliases or generic `VIDVEIL_*` mappings. `DOMAIN` becomes HTTPS by default, HTTP when `PORT=80`, and is never saved. Every resolved server URL must identify VidVeil through `/api/autodiscover`.

The client also reads operating-system and terminal environment values for
display, session, locale, shell, and Windows path detection. These values do not
configure `cli.yml`:

| Variables | Use |
|-----------|-----|
| `DISPLAY`, `WAYLAND_DISPLAY`, `SESSIONNAME`, `__CFBundleIdentifier` | Detect a local graphical session for GUI mode. |
| `SSH_CLIENT`, `SSH_TTY`, `SSH_CONNECTION`, `MOSH` | Detect a remote session and keep it out of native GUI mode. |
| `TERM`, `STY`, `TMUX` | Detect terminal capabilities and multiplexers. |
| `LANG`, `LC_ALL`, `LC_CTYPE` | Select the system language and Unicode terminal output when no higher-priority setting applies. |
| `COLORFGBG` | Select the terminal background theme when `tui.theme` is set to `system`. |
| `SHELL` | Select the user's shell for shell integration. |
| `APPDATA`, `LOCALAPPDATA` | Locate the user's CLI configuration, data, cache, and log directories on Windows. |
| `TZ` | Select the local machine timezone for CLI, TUI, and GUI timestamps. |
| `NO_COLOR` | Disable ANSI color output when set. |

## Commands

### search

Search for videos across enabled engines.

```bash
vidveil-cli search [flags] <query>
vidveil-cli <query>  # shortcut
```

**Flags:**

| Flag | Description |
|------|-------------|
| `--limit <n>` | Number of results |
| `--page <n>` | Page number (default: 1) |
| `--engines <list>` | Comma-separated list of engines |

**Examples:**

```bash
# Basic search
vidveil-cli search "amateur"

# Limit results
vidveil-cli search --limit 20 "test query"

# Search specific engines
vidveil-cli search --engines pornhub,xvideos "query"

# Output as JSON
vidveil-cli --format json "query"

# Using bang shortcuts in query
vidveil-cli search "!ph amateur"        # PornHub only
vidveil-cli search "!ph !xv amateur"    # PornHub + XVideos
```

### engines

List available search engines.

```bash
vidveil-cli engines [flags]
```

**Flags:**

| Flag | Description |
|------|-------------|
| `--enabled` | Show only enabled engines |
| `--disabled` | Show only disabled engines |
| `--all` | Show all details (tier, method, preview, download) |

**Examples:**

```bash
# List all engines
vidveil-cli engines

# List enabled only
vidveil-cli engines --enabled

# Full details as JSON
vidveil-cli engines --all --format json
```

### bangs

List bang shortcuts for quick engine selection.

```bash
vidveil-cli bangs [flags]
```

**Flags:**

| Flag | Description |
|------|-------------|
| `--search <term>` | Filter bangs by name |

**Examples:**

```bash
# List all bangs
vidveil-cli bangs

# Filter bangs
vidveil-cli bangs --search porn
```

### probe

Test engine availability, capabilities, and response times.

```bash
vidveil-cli probe [flags]
```

**Flags:**

| Flag | Description |
|------|-------------|
| `--all` | Probe all available engines |
| `--engines <list>` | Comma-separated list of engines to probe |
| `--query <text>` | Test query to use (default: `test`) |

**Examples:**

```bash
vidveil-cli probe --all
vidveil-cli probe --engines pornhub
vidveil-cli probe --engines pornhub,xvideos --query "amateur"
```

### health

Check the configured server's public health endpoint.

```bash
vidveil-cli health
```

The command prints a short status line, or JSON when `--format json` is set.

### favorites

Manage favorites associated with an owner token. Listing and mutations require
the token for the owner whose favorites should be accessed.

```bash
vidveil-cli favorites list
vidveil-cli favorites add --url https://example.test/video --title "Example video" --source example
vidveil-cli favorites remove 17
vidveil-cli favorites clear --yes[=BOOL]
```

`list` supports the global table, JSON, and plain output formats.
`clear` requires a truthy `--yes` value to confirm deletion of every favorite
belonging to the configured token. The flag accepts the shared truthy/falsy
values when written as `--yes=BOOL`.

When the first favorite creates an anonymous owner, the server issues a primary
owner token. The CLI saves it to `auth.token` in the selected profile, or to the
configured token file when one is selected, and does not print it. The TUI and
GUI use the same secure storage behavior.

### api

Use `api request` to access any REST route, including routes that do not have a
dedicated command. The path must be server-relative and begin with `/api/`.
Configured bearer credentials are sent to that API route. JSON request bodies
can be passed directly or read from a file; non-JSON bodies are rejected.

```bash
vidveil-cli api request GET /api/v1/stats
vidveil-cli api request GET '/api/v1/engines/health'
vidveil-cli api request POST /api/v1/search/batch --data-file requests.json
vidveil-cli api request GET '/api/v1/proxy/thumbnails?url=https%3A%2F%2Fexample.test%2Fimage.jpg' > image.jpg
```

Methods are `GET`, `HEAD`, `POST`, `PUT`, `PATCH`, and `DELETE`. Successful
JSON responses are written to stdout with `owner_token` and `linked_token`
values redacted. A newly issued primary owner token is saved securely. Binary
responses are streamed to stdout. Error responses use the CLI error path.
For a route that creates, reveals, or rotates a linked token, pass
`--token-output-file FILE`; the token is written there with owner-only
permissions and is never printed. Its parent directory must also be private.
The TUI and GUI API request screens provide private token-file and binary
output fields. Binary responses require an output path in those screens.

### login

Save the server address and API token for future CLI use.

```bash
vidveil-cli login
```

Prompts for server address and API token, then saves:

- server address to the selected config file (default: `cli.yml`)
- API token to the default token file

### shell integration

Generate shell completions or shell init snippets.

```bash
vidveil-cli --shell completions [shell]
vidveil-cli --shell init [shell]
```

If `shell` is omitted, the CLI auto-detects it from `$SHELL` and falls back to `bash`.

Completion scripts are available for `bash`, `zsh`, `fish`, `powershell`, and `pwsh`. Requests for `sh`, `dash`, or `ksh` return a usage error (exit code 2) because these shells do not support programmable completion. Their `init` snippets print a comment line, so evaluating the snippet is a safe no-op.

**Examples:**

```bash
# Auto-detect the current shell
vidveil-cli --shell init

# Bash completions
vidveil-cli --shell completions bash > ~/.local/share/bash-completion/completions/vidveil-cli

# Source directly in the current shell
source <(vidveil-cli --shell completions bash)

# Zsh init snippet
vidveil-cli --shell init zsh
```

## Configuration File

The CLI stores configuration in a platform-specific `cli.yml` file:

| Platform | Path |
|----------|------|
| Unix-like | `~/.config/apimgr/vidveil/cli.yml` |
| Windows | `%APPDATA%\apimgr\vidveil\cli.yml` |

The file is created automatically on first run with sane defaults. `tui.theme`
accepts `dark`, `light`, or `system`; `system` reads the final semicolon-
delimited `COLORFGBG` field and selects dark for `0`–`6`, light for `7`–`15`,
and dark when the value is missing, malformed, or out of range.

When `--config` is provided, the client resolves it like this:

- `--config test` -> platform config dir + `test.yml`
- `--config dev.yaml` -> platform config dir + `dev.yaml`
- `--config ~/custom/cli.yml` -> explicit absolute path

```yaml
server:
  url: ""
  api_version: v1
  timeout: 30s
  retry: 3
  retry_delay: 1s

auth:
  token: ""
  token_file: ""

output:
  # table, json, or plain
  format: table
  quiet: false
  verbose: false

terminal:
  # auto, or any truthy/falsey value
  color: auto
  # Optional truthy/falsey value; leave unset for automatic behavior
  # emoji: true
  # auto, always, or never
  pager: auto

logging:
  level: warn
  file: ""
  rotate: weekly,50MB
  retention: none

cache:
  response_expiry: 5m
  max_size: 100MB

tui:
  enabled: true
  theme: dark
  mouse: true
  unicode: true

Mouse input is enabled when `tui.mouse` is true and the CLI is running in an
interactive non-dumb terminal. The mouse wheel moves through menus and lists;
clicking a menu item opens that command. Unicode symbols require `tui.unicode`
to be enabled and a terminal with a verified UTF-8 output capability; other
terminals use ASCII. `NO_COLOR` affects colors only.

display:
  mode: auto

defaults:
  lang: auto

update:
  auto_install: false

debug: false
```

The client caches successful JSON `GET` responses in its private user cache
directory when `cache.response_expiry` is greater than zero. Entries are
isolated by server, request headers, and a hash of the active token; token
values are never written as cache keys. Expired entries are revalidated and
the oldest entries are removed to stay under `max_size`. Responses marked
`no-store` are not cached. Set `response_expiry: 0` to disable caching.

Language defaults live at `defaults.lang`; logging settings live under
`logging.*`.
`server.timeout` in `cli.yml` bounds ordinary calls. File transfers use the server's fixed stall timeout; the client has no timeout flag.
Update checks run once per invocation, so `update.check_interval` is not a
supported setting.

### Configuration Priority

Settings are resolved with command-line flags taking precedence over saved values.

In practice:

1. `--server`, `--token`, `--token-file`, `--format`, `--color`, `--debug`, and `--lang`
2. Environment variables listed above, with `VIDVEIL_SERVER_URL` and `VIDVEIL_TOKEN` taking precedence over `DOMAIN` and `TOKEN`
3. Default `cli.yml` config file
4. Default token file
5. Built-in defaults such as the 30 second timeout; the embedded `OfficialSite` is tried as a conditional server candidate only when its `/api/autodiscover` identifies this project

Server candidates are tried in this order: `--server`, `VIDVEIL_SERVER_URL`, `DOMAIN` with optional `PORT`, `server.url` in `cli.yml`, then embedded `OfficialSite`. An invalid explicit flag or environment URL is an error. An invalid saved or embedded URL is skipped. When none passes discovery, interactive use opens setup and noninteractive use exits with setup instructions. `--help` shows the embedded `OfficialSite` as the `--server` default when set.

## Token Storage

Tokens can be stored in multiple locations:

| Location | Method |
|----------|--------|
| Config file | `auth.token` or `auth.token_file` in `cli.yml` |
| Token file | Default CLI token file at `~/.config/apimgr/vidveil/token` on Unix-like systems |
| Environment | `VIDVEIL_TOKEN` or the `TOKEN` fallback |
| Command flag | `--token` or `--token-file` |

## Output Formats

### Table (default)

```
TITLE                                              DURATION  ENGINE    URL
-----                                              --------  ------    ---
Video Title One                                    10:30     pornhub   https://...
Video Title Two                                    05:45     xvideos   https://...

Found 25 results for "query"
```

### JSON

```json
{
  "ok": true,
  "query": "query",
  "count": 25,
  "results": [
    {
      "title": "Video Title One",
      "url": "https://...",
      "duration": "10:30",
      "engine": "pornhub"
    }
  ]
}
```

### Plain

```
Video Title One
  https://...
  Duration: 10:30  Views: 1.2M

Video Title Two
  https://...
  Duration: 05:45  Views: 500K

Found 25 results for "query"
```

## Bang Syntax

Bangs are shortcuts for targeting specific search engines:

| Bang | Engine |
|------|--------|
| `!ph` | PornHub |
| `!xv` | XVideos |
| `!xn` | xnxx |
| `!rt` | RedTube |
| `!yp` | YouPorn |

Use `vidveil-cli bangs` to see all available bangs.

**Usage:**

```bash
# Single engine
vidveil-cli search "!ph amateur"

# Multiple engines
vidveil-cli search "!ph !xv !rt amateur"
```

## Interactive TUI Mode

When launched without arguments in an interactive terminal, the CLI opens a
full-screen TUI menu. It lists the CLI commands in help order and provides a
view for each command:

The layout adapts to terminal size. Small terminals keep a single-column view
with abbreviated labels; wide terminals show search results in columns with a
details pane for the selected result. Ultrawide terminals use a multi-pane
layout, while massive terminals tile results and display the full result set
without a vertical scroll limit. Resizing updates the layout immediately.

- `search`: query, page, result limit, and engine filters; result navigation and browser opening
- `engines`: all/enabled/disabled filters and refresh
- `bangs`: live filter input for shortcuts
- `probe`: engine and query inputs with verbose capability and field details
- `login`: server URL and masked token inputs, saved through the CLI config/token files

Health, favorites, and direct API requests are available in standard command mode.

### TUI Keyboard Shortcuts

| Key | Action |
|-----|--------|
| `Enter` | Execute search |
| `↑/↓` | Navigate results |
| `k` / `j` | Move up or down; in a multi-column view, move by row |
| `h` / `l` | Move left or right across columns |
| `g` / `G` | Select the first or last item |
| `Enter` (on result) | Open in browser |
| `o` | Open selected result in browser |
| `/` | Start a new search |
| `Esc` | Close help or clear current search |
| `q` or `Ctrl+C` | Quit |
| `?` | Show help |

The native GUI uses the same command order and includes search, engine and bang
lists, engine probing, login, and a first-run server setup screen with connection
and optional token checks. Its controls support Tab and
Shift+Tab focus navigation and Enter or Space activation. API errors open a
focus-managed dialog; the TUI shows API error messages inline.
The current GUI does not expose its widget tree through operating-system
screen-reader APIs. Use CLI commands for screen-reader access; the full-screen
TUI is not a screen-reader interface.

## Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | General runtime error not covered by a more specific code |
| 2 | Usage error (bad flag, missing argument, or unknown child command) |
| 65 | Invalid input data or validation failure |
| 66 | Requested resource does not exist |
| 69 | Server or required service is unavailable |
| 74 | File or device I/O error |
| 75 | Temporary failure; retry or restart may succeed |
| 77 | Authentication or permission failure |
| 78 | CLI configuration error |

## Examples

### Typical Workflow

```bash
# First run - setup wizard
vidveil-cli

# Quick searches
vidveil-cli "amateur"
vidveil-cli "!ph amateur"

# Check available engines
vidveil-cli engines --enabled

# Get JSON for scripting
vidveil-cli --format json "query" | jq '.results[].url'

# Pipe to other tools
vidveil-cli --format plain "query" | head -20
```

### Scripting

```bash
#!/bin/bash
# Search and download thumbnails

results=$(vidveil-cli --format json "query")
echo "$results" | jq -r '.results[].thumbnail' | while read url; do
    curl -q -LSsfO "$url"
done
```

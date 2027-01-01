# VidVeil

[![CI](https://github.com/apimgr/vidveil/actions/workflows/ci.yml/badge.svg)](https://github.com/apimgr/vidveil/actions/workflows/ci.yml)
[![GitHub release](https://img.shields.io/github/v/release/apimgr/vidveil)](https://github.com/apimgr/vidveil/releases)
[![License](https://img.shields.io/badge/license-MIT%20source%20%7C%20GPL--3.0%20binaries-blue.svg)](LICENSE.md)
[![Docs](https://readthedocs.org/projects/vidveil/badge/?version=latest)](https://vidveil.readthedocs.io/)

## About

Privacy-respecting meta search for adult video content. The search-history list is stored in your browser, not as per-visitor history on the server. Privacy-filtered query text and timestamps may appear in public recent-search feeds. Configured access logs may include request paths, IP addresses, and other request metadata; custom formats can include query strings. Optional analytics run only when configured by the operator and after visitor consent. Aggregates results from 27 registered video engines by default, with bang shortcuts for targeted searches.

## Official Site

https://x.scour.li

**Repository**: https://github.com/apimgr/vidveil

---

## Features

| Feature | Description |
|---------|-------------|
| **Privacy First** | Search history stays in the visitor's browser; the server has no per-visitor history, though filtered queries may appear in public feeds; configured logs may include request metadata and custom formats can include query strings; optional analytics require operator configuration and visitor consent; the privacy page lists applicable export, correction, and deletion rights, and Tor renders external policy links as plain text |
| **27 Engines** | Aggregates results from 27 registered adult video sites by default |
| **Bang Search** | Use `!ph`, `!xh`, `!rt` to search specific sites |
| **Fast APIs** | Direct JSON API integration with PornHub, RedTube, Eporner |
| **SSE Streaming** | Real-time result streaming as engines respond |
| **Video Previews** | Hover (desktop) and swipe (mobile) preview for 8+ engines, with thumbnail fallback when video preview is unavailable |
| **Thumbnail Proxy** | All thumbnails proxied to prevent engine tracking |
| **Private Favorites** | Save, organize, export, and import favorites; browser imports use `/favorites/import` and return to `/favorites`, where a newly created primary token is revealed once. Favorite links follow the visitor's open-in-new-tab preference. The `/favorites` actions are ordered Import, Export, Clear all; the confirmation appears only after selecting Clear all. Import JSON backups, pasted video URLs, or HTML/text link files with title, description, thumbnail, and playable preview metadata from supported sources. URL imports preserve input order and skip unavailable or unsupported links. When the favorites page opens, saved thumbnail and preview metadata are refreshed from each registered source when available; if a source no longer provides media metadata, saved URLs are preserved. |
| **Preference Sync** | Visitor preferences stay in browser cookies and can be exported or imported with a shareable URL or code |
| **Offline Access** | Installable PWA with offline copies of eligible public information pages; private pages and forms are never cached or submitted offline |
| **Autocomplete** | Bang shortcuts, performer names, and search terms autocomplete |
| **Related Searches** | Server-generated related search suggestions |
| **Semantic Search** | AND-based filtering with synonym expansion across 27 categories |
| **Overlay Access** | Tor hidden service support; I2P eepsite enabled in container images and opt-in on bare-metal and VMs |
| **8 Languages** | English, Arabic, German, Spanish, French, Italian, Japanese, and Chinese |
| **AI Integration** | OpenAPI-generated MCP tools and configurable `llms.txt` discovery |
| **GeoIP Policy** | Always-on country policy checks; content-ID restrictions remain empty because search results are transient |
| **Traffic Protection** | Configurable request limits, trusted IP allowlists, permanent CIDR blocks, and persistent temporary blocks for request floods |
| **Operator Management** | Configure through `server.yml`, `server.d/` drop-ins, `secrets.yml`, and the CLI; create, verify, and restore encrypted or unencrypted backups with the maintenance CLI ([backup guide](docs/admin-guide/backup.md)) |
| **Self-Contained Server** | Assets are embedded; no external runtime service is needed for standard operation |
| **Docker Ready** | Alpine-based container with tini |

---

## Production

### Docker (Recommended)

```bash
mkdir -p "$HOME/vidveil-deployment"
cd "$HOME/vidveil-deployment"
docker run -d \
  --name vidveil \
  -p 172.17.0.1:64580:80 \
  -v ./volumes/config:/config:z \
  -v ./volumes/data:/data:z \
  ghcr.io/apimgr/vidveil:latest
```

### Docker Compose

```bash
mkdir -p "$HOME/vidveil-deployment"
cd "$HOME/vidveil-deployment"
curl -q -LSsfO https://raw.githubusercontent.com/apimgr/vidveil/main/docker/docker-compose.yml
docker compose up -d
```

### Binary Download

Download the latest binary for your platform from [Releases](https://github.com/apimgr/vidveil/releases).
Release artifacts cover Linux, macOS, Windows, and FreeBSD on amd64 and arm64;
see the [complete server and CLI artifact names](docs/installation.md#release-artifacts).

```bash
# Linux (amd64)
curl -q -LSsfO https://github.com/apimgr/vidveil/releases/latest/download/vidveil-linux-amd64
chmod +x vidveil-linux-amd64
./vidveil-linux-amd64
```

For automatic server and CLI installation on Linux, macOS, or FreeBSD, use
[`scripts/install.sh`](scripts/install.sh); see the
[installation guide](docs/installation.md#installer-script).

### systemd

Install the downloaded Linux binary as a system service:

```bash
sudo install -m 0755 vidveil-linux-amd64 /usr/local/bin/vidveil
sudo /usr/local/bin/vidveil --service --install
```

The service manager starts VidVeil after installation. Its configuration and
data paths are created on first run; see the [installation guide](docs/installation.md#service-installation).

### Configuration reset

VidVeil does not migrate older configurations or database schemas. This
project enables a startup reset for installations recorded before the current
cutoff, `202701010808`. The reset removes application-owned configuration,
data, cache, log and backup contents and the application's database tables.
It preserves database connection settings, SSL files, Tor and I2P directories,
and audit logs. Operators must configure the service again; deleted data and
backups cannot be restored. See the [configuration guide](docs/configuration.md#reset-cutoff)
for the full reset behavior.

---

## Client

A companion CLI client (`vidveil-cli`) is available for interacting with the server API from the terminal.
The same eight OS/architecture combinations are published; see the [artifact table](docs/installation.md#release-artifacts).

### Install

```bash
# Download latest release
curl -q -LSsfO https://github.com/apimgr/vidveil/releases/latest/download/vidveil-cli-linux-amd64
chmod +x vidveil-cli-linux-amd64
sudo mv vidveil-cli-linux-amd64 /usr/local/bin/vidveil-cli
```

### Configure

```bash
# Prompt for the server address and token; save them in the CLI's protected files
vidveil-cli login
```

### Usage

```bash
# Show help
vidveil-cli --help

# Search from the command line
vidveil-cli search "query"

# List engines
vidveil-cli engines

# View bangs
vidveil-cli bangs

# Manage favorites
vidveil-cli favorites list
vidveil-cli favorites add --url https://example.test/video --title "Example video"
```

Running `vidveil-cli` without a command selects its interface from the local
environment. On supported Linux, macOS, and Windows targets, the same client
binary opens the native GUI when a local display is available; otherwise it
uses the TUI in an interactive terminal. FreeBSD has no native GUI and uses
the TUI or CLI modes. On first launch, the GUI provides a native server setup
and connection check.
The current GUI does not expose its widget tree through operating-system
screen-reader APIs. Use the CLI commands for screen-reader access; the full-screen
TUI is not a screen-reader interface.

---

## Configuration

Configuration file location (created on first run):

| Platform | Path |
|----------|------|
| Linux (root) | `/etc/apimgr/vidveil/server.yml` |
| Linux (user) | `~/.config/apimgr/vidveil/server.yml` |
| macOS (system) | `/Library/Application Support/apimgr/vidveil/server.yml` |
| macOS (user) | `~/Library/Application Support/apimgr/vidveil/server.yml` |
| Windows (system) | `%ProgramData%\apimgr\vidveil\config\server.yml` |
| Windows (user) | `%AppData%\apimgr\vidveil\server.yml` |
| Docker | `/config/vidveil/server.yml` |

`server.yml` is the base configuration. Optional `server.d/*.yml` and
`server.d/*.yaml` files override it in byte-wise filename order; credentials
belong in `secrets.yml`. Any setting may live in `server.yml` or a drop-in.
See the [configuration guide](docs/configuration.md) for precedence and file
handling.

### Common Environment Variables

| Variable | Description | Default |
|----------|-------------|---------|
| `MODE` | `production`, `development`, or `debug` | `production` |
| `LISTEN` | Listen address | `[::]` (dual-stack; `0.0.0.0` selects IPv4 only) |
| `PORT` | Listen port | Random `64xxx` (`80` in containers) |
| `CONFIG_DIR` | Config directory | Platform-specific |
| `DATA_DIR` | Data directory | Platform-specific |

The [configuration guide](docs/configuration.md#environment-variables) lists
all server and CLI environment variables, their precedence, and first-run
behavior.

---

## API

### Authentication and Favorites

Search and browsing are public. Favorites are private to an anonymous owner; the
first saved favorite creates an owner token. Save the primary token securely to
restore access on another browser at `/server/preferences/tokens`. Create a
separate linked token for each API or MCP client, choosing `read` or
`read-write` access and an expiry; read-only tokens cannot change favorites.
Do not use the primary or operator token for automation. API clients send owner
tokens as Bearer credentials. The token page can issue a new primary token when no primary
cookie exists, restore an existing token, reveal or rotate tokens, and create
and manage linked tokens. It works without JavaScript. See the
[authentication guide](docs/api/authentication.md) and
[token management guide](docs/user-guide/preferences.md#owner-tokens).

Restoring a different primary token while this browser has an owner token merges
the browser's favorites and linked tokens into the restored owner. Duplicate
favorites are collapsed, name conflicts are suffixed, and the previous primary
remains usable as a linked read-write token. The restore is refused if the
result would exceed the active linked-token limit.

### Search

Search results are collected from enabled engines until they respond or the
request reaches its bounded deadline. The server applies the selected filters,
sort order, and pagination, and reports the aggregate count collected from
responding engines rather than only the displayed page. Upstream sites do not
consistently expose all-pages hit counts, so this count covers results returned
for the requested upstream page. Omitting an engine selection searches all
enabled engines.

```
GET /api/v1/search?q={query}&page={page}&engines={engines}
```

**Parameters:**
- `q` - Search query (supports bangs like `!ph amateur`)
- `page` - Page number (default: 1)
- `engines` - Comma-separated engine names, or `tier1` (top 5), `tier12` (top 8) (optional)
- `show_ai` - `1` to include AI-generated results
- `min_quality` - Minimum result quality score (integer)
- `preview_first` - `1` to prioritise results with video preview URLs
- `min_duration` - Minimum video duration in seconds

### Homepage

```http
GET /api/v1/homepage
```

Returns the homepage title, description, and sections in the standard success
envelope. The `/` HTML page renders the same content.

**Response:**
```json
{
  "ok": true,
  "data": {
    "title": "Video Search",
    "description": "Search videos across sources with a privacy-first experience.",
    "badge": null,
    "lead_component": "Search and suggestions",
    "actions": [],
    "stats": [],
    "sections": [
      { "id": "recent-searches", "title": "", "description": "", "component": "Recent searches" }
    ]
  }
}
```

### Search Stream (SSE)

```
GET /api/v1/search?q={query}
Accept: text/event-stream
```

Returns Server-Sent Events with results as each engine responds. The same `/api/v1/search` endpoint switches to SSE mode when the `Accept: text/event-stream` header is present.

### Bangs

```
GET /api/v1/bangs
GET /api/v1/bangs/autocomplete?q={partial}
```

### Engines

```
GET /api/v1/engines
GET /api/v1/engines/{name}
```

### Health

```
GET /api/v1/server/healthz
GET /api/v1/server/healthz.txt
GET /server/healthz.txt
```

The canonical frontend health route is `/server/healthz`.
The browser page shows version, runtime, feature, component, and public-safe
statistics, and remains usable when JavaScript is disabled.
API health is JSON by default; request the `.txt` form or send
`Accept: text/plain` for text. The root `/healthz` alias is disabled by
default and has no suffix form.
During automatic maintenance, the health endpoint's `maintenance` object
provides public-safe recovery state and fix guidance. Detailed diagnostics are
available in the server log; there is no separate `/api/v1/status` endpoint.
Health output reports `features.cache.fallback` when the external counter cache
uses in-process counters. With a remote primary database, it also reports
`features.database.fallback` and marks `checks.database` as `degraded` only
while the complete local mirror is authoritative.
When the remote database is unreachable and a complete mirror exists, reads and
writes use the local SQLite mirror. Writes are journaled locally and replayed
in order when the remote returns; remote values win on conflicts. During the
recovery full sync, writes return `503 MAINTENANCE` with `Retry-After: 5` and
`details.reason=database_sync`. Without a complete mirror, database maintenance
keeps server-side writes unavailable; cookie-only consent, opt-out, and
announcement-dismissal forms remain available because they do not depend on
server storage.
Malformed operator tokens and unreadable `secrets.yml` files appear as named
degraded reasons in health responses; credential values are never included.
`maintenance.self_healing.max_attempts: 0` retries without a limit. A
positive limit stops retries after that many failed checks, records an exhausted
health state, and requires correcting the cause and restarting the service.

### Server Pages and API Documentation

| Endpoint | Description |
|----------|-------------|
| `/server/about` | Application description and version |
| `/server/privacy` | Configured privacy policy |
| `/server/dpo` | DPO contact and privacy-policy link |
| `/server/help` | Application help |
| `/server/terms` | Terms of service |
| `/server/security` | Security contacts and reporting guidance |
| `/server/security/policy` | Coordinated disclosure policy |
| `/server/security/thanks` | Security researcher acknowledgments |
| `/server/security/report/{tracking_id}` | One-time security report status |
| `/server/healthz` | Public health page |
| `/server/docs/swagger` | Swagger UI |
| `/api/v1/server/swagger` | OpenAPI JSON (`/api/swagger` alias) |
| `/api/v1/server/graphql` | GraphQL endpoint (POST and query-only GET; POST alias at `/api/graphql`) |
| `/server/docs/graphql` | GraphiQL playground |
| `/server/help/mcp` | MCP connection guide |
| `/server/preferences/tokens` | Restore and manage owner tokens |
| `/server/preferences/sync` | Export and import browser preferences |
| `/server/preferences` | Configure visitor preferences |
| `/server/contact` | Contact form and public contact details |
| `/feed.xml` | Atom feed of privacy-filtered recent searches |
| `/rss.xml` | RSS feed of privacy-filtered recent searches |
| `/.well-known/llms.txt` | AI-agent discovery (`/llms.txt` alias) |
| `/mcp` | MCP Streamable HTTP endpoint |

---

## Other

### Bang Search

Use bang shortcuts to search specific engines:

| Bang | Engine | Example |
|------|--------|---------|
| `!ph` | PornHub | `!ph amateur` |
| `!xh` | xHamster | `!xh milf` |
| `!rt` | RedTube | `!rt blonde` |
| `!xv` | XVideos | `!xv teen` |
| `!ep` | Eporner | `!ep hd` |
| `!yp` | YouPorn | `!yp pov` |

**Multiple bangs**: `!ph !rt amateur` searches both PornHub and RedTube.

**Full list**: See `/api/v1/bangs` for bang shortcuts for the 27 registered engines.

### Supported Engines

The 27 registered engine IDs are `3movs`, `alphaporno`, `anyporn`, `drtuber`,
`eporner`, `flyflv`, `hqporner`, `lovehomeporn`, `nuvid`, `nubilesporn`,
`pornhat`, `pornflip`, `pornhub`, `pornone`, `porntop`, `porntrex`,
`redtube`, `sunporno`, `tnaflix`, `tube8`, `xbabe`, `xhamster`, `xnxx`,
`xxxymovies`, `xvideos`, `youporn`, and `youjizz`. Current bang shortcuts and runtime
availability are returned by the engines API (`/api/v1/engines`) and bangs API
(`/api/v1/bangs`).

### Operator Management

VidVeil has no admin web UI or runtime configuration API. Operators configure
the server through its files and CLI; operator-token-protected API endpoints
provide only their documented operational actions. See the
[configuration guide](docs/configuration.md), [CLI reference](docs/cli.md),
the [translation guide](docs/translating.md), and [API reference](docs/api/rest.md).

### Server CLI

```bash
vidveil [options]

Common options:
  --help, --version, --status
  --mode <production|development|debug>
  --config <dir> --data <dir> --cache <dir> --log <dir> --backup <dir>
  --pid <file> --address <addr> --port <port> --baseurl <path>
  --daemon[=BOOL] --debug[=BOOL] --color <auto|on|off> --lang <code>
  --shell <completions|init|help>
  --service <command>
  --maintenance <command>
  Maintenance commands: backup, restore, update, mode, setup, pgp, security,
    secret, token, data, compliance, scheduler, email, tor
  --maintenance scheduler <list|show|run|enable|disable|history>
  --update [check|yes|branch <stable|beta|devel>]
  tor <command>
```

Run `vidveil --help` for the option list and `vidveil <flag> --help` (for
example, `vidveil --service --help`) for full command-group details.

---

## Development

### Requirements

- Docker (required for builds)
- Make
- Docker (required for unit and basic integration tests)
- Incus (optional, for full systemd/OpenRC integration tests)

### Build

```bash
make build          # Debug server and CLI binaries for all 8 OS/architecture pairs
make test           # Run lint, vulnerability, unit, coverage, log-redaction, and binary checks
make release        # Create local production artifacts and checksums; no tag or publish
make docker         # Build and check the local-platform image locally
make clean          # Remove binaries and release artifacts
make help           # List the supported targets
```

Build binaries are written under
`${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil/go/bin/`; release artifacts use
the matching `go/release/` directory under the same project temp root.

### Test

```bash
./tests/run_tests.sh    # Docker-only basic integration tier
./tests/docker.sh       # Quick Docker binary checks
./tests/incus.sh [systemd|openrc|all] # Full suite; defaults to both init systems
./tests/e2e.sh          # On-demand browser suite
./tests/database_compatibility.sh # Manual cross-driver and date-range checks
```

`tests/docker.sh` builds and runs the server and CLI, checks content negotiation,
executes their generated completion scripts in Bash, Zsh, Fish, PowerShell, and
`pwsh`, verifies the installer rejects unsupported release platforms, and
checks Tor and I2P health in the application container. It reports `SKIP: no
outbound network` when overlay bootstrap cannot be verified; set
`REQUIRE_OVERLAY=1` to require both overlays to become healthy. The shipped
image is checked after `make docker` and in CI.
The manual database compatibility suite starts disposable local instances of
libSQL, PostgreSQL, MySQL, MariaDB, and MSSQL; scheduled CI runs it weekly.

Set `E2E_TEST_FILTER=TestName` before `tests/e2e.sh` to run one matching
browser test.

The browser suite includes pinned axe-core 4.13.0 accessibility and contrast
checks. Its script and MPL-2.0 license are vendored under `tests/e2e/vendor/`;
the check runs through chromedp without a Node runtime.

### Platforms

| OS | Architecture |
|----|--------------|
| Linux | amd64, arm64 |
| macOS | amd64, arm64 |
| Windows | amd64, arm64 |
| FreeBSD | amd64, arm64 |

---

## Disclaimer

This software is provided "as is" without warranty of any kind. Use at your own risk.

- **No Warranty**: The authors are not responsible for any damages, data loss, or issues arising from use of this software
- **Legal Compliance**: This software is a search aggregator. Users are responsible for ensuring compliance with applicable laws and regulations in their jurisdiction
- **Third-Party Services**: This software connects to external adult video sites; their terms of service and content policies apply separately
- **Content**: VidVeil does not store or distribute content — it only indexes metadata from third-party sites
- **Security**: While we strive to follow security best practices, no software is guaranteed to be free of vulnerabilities
- **Production Use**: Evaluate thoroughly before deploying in production environments

By using this software, you acknowledge that you have read and understood this disclaimer.

---

## License

Source code: MIT. Built binaries and images: GPL-3.0-or-later. See [LICENSE.md](LICENSE.md).

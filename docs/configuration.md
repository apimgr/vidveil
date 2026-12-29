# Configuration

## Files

The configuration directory is `{config_dir}`. Its platform defaults are:

| Platform | Path |
|---|---|
| Linux (root) | `/etc/apimgr/vidveil/server.yml` |
| Linux (user) | `~/.config/apimgr/vidveil/server.yml` |
| macOS (system) | `/Library/Application Support/apimgr/vidveil/server.yml` |
| macOS (user) | `~/Library/Application Support/apimgr/vidveil/server.yml` |
| Windows (system) | `%ProgramData%\apimgr\vidveil\config\server.yml` |
| Windows (user) | `%AppData%\apimgr\vidveil\server.yml` |
| Docker | `/config/vidveil/server.yml` |

Override the detected config root with `--config`. If `server.yaml` exists
without `server.yml`, startup renames it to `server.yml`. On first run, the
server creates `server.yml` as the base file and `secrets.yml` for credentials;
it does not create a commented template or a drop-in. Optional
`server.d/*.yml` and
`server.d/*.yaml` drop-ins override it in byte-wise filename order. Hidden
files, backups (`*.bak`, `*~`, `*.orig`), other extensions, and
subdirectories are ignored. Credentials belong in the single `secrets.yml`
file. A symlinked drop-in is read through its target without changing it, and
`server.d/` itself may be a symlink. Configuration files use mode `0600`;
`server.d/` uses mode `0700`. Startup corrects modes when possible. An
unfixable file that is already private can be read with one warning; an
unfixable file readable or writable by group or others stops startup. On hot
reload, a file with unsafe permissions is rejected and the last good settings
remain active. The server watches these files and the data assets directory
for changes.

## Precedence

Configuration is merged from lowest to highest priority: built-in defaults,
`server.yml`, each `server.d/` drop-in in byte-wise filename order,
`secrets.yml`, every-start environment variables, then command-line flags.
Maps merge recursively; a higher scalar or list replaces the lower value.

For example, if `server.yml` sets `server.port: 8080`,
`server.d/20-network.yml` sets `server.port: 8081`, and the environment
sets `PORT=8082`, the effective value is `8082`. The `--port` flag takes
precedence over all three when supplied.

## Terminal output

`output.color` accepts `auto` or a truthy/falsey value and defaults to
automatic detection. `output.emoji` defaults to automatic detection and
accepts a truthy/falsey value. `VIDVEIL_OUTPUT_COLOR` and
`VIDVEIL_OUTPUT_EMOJI` supply the corresponding values at startup. Both
settings apply only when stdout is a capable terminal and `NO_COLOR` is unset
or empty. A non-empty `NO_COLOR` disables color and emoji regardless of flags,
configuration, or environment settings. `TERM=dumb` disables configured
color and all emoji; the CLI `--color=on` flag can restore ANSI color only.

Directory startup paths use a dedicated order: the matching flag, the matching
environment variable, the YAML `data.dir`, `cache.dir`, `log.dir`, or
`backup.dir` value, then the platform default. `config.dir` is accepted but
ignored; `--config`, `CONFIG_DIR`, or the platform default selects the
directory before the file is read. The server creates the resolved directories
at startup. Changing any of these five YAML keys during hot reload keeps the
active paths and reports that a restart is required.

## Missing, empty and invalid values

Missing, `null`, or empty values fall through to the next lower layer unless
the key explicitly defines empty as a real value. Invalid values are ignored;
one warning names the file, line, and key, and the next lower value applies.
Values shadowed by an every-start environment variable or command-line flag
are not validated in the files. An unparseable file is skipped at startup. If
hot reload rejects an unparseable version, the last good version remains
active; a file that has never loaded successfully contributes no values.
Invalid settings do not stop startup. A directory that cannot be created or
read, or a required private path whose access cannot be restricted, can stop
startup.
The keys for which an empty value is meaningful are:

- `server.port`: select and save an unused port in the 64xxx range on first
  run.
- `server.token`: generate and save an operator token in `secrets.yml`.
- `security.encryption_key`: generate and save the at-rest encryption key in
  `secrets.yml`.
- `ssl.key`: use the key contained in the configured `ssl.cert` file.
- `server.baseurl`: serve from the root path.
- `db.driver`: use SQLite.
- `db.url`: use SQLite at `{db_dir}/server.db`.
- `web.cors`: disable CORS headers.
- `web.headers.dns_prefetch_control`: omit the header and use the browser
  default.
- `web.security.policy`: show the built-in safe-harbor text.
- `log.level`: use the level selected by application mode.
- `log.syslog.address`: disable remote syslog.
- `log.audit.group`: do not grant a group access to the audit log.
- `metrics.loki.url`: disable Loki forwarding.
- `metrics.loki.token.pull`, `metrics.prometheus.token`,
  `metrics.grafana.token`: generate and save their token in `secrets.yml`
  when unset.
- `ssl.letsencrypt.email`: use `contact.admin.email`.
- `contact.general.email`: publish no general contact address.
- `notify.email.from_name`: use the application title.
- `notify.email.from_email`: use `no-reply@{fqdn}`.
- `notify.email.reply_to`: omit the Reply-To header.
- `notify.email.smtp_host`: autodetect a local mail server.
- `update.cli_min_version`: do not enforce a minimum CLI version.
- `tor.contact_email`: publish no contact e-mail in Tor responses.
- `tor.binary`: detect the Tor executable.
- `i2p.binary`: detect the `i2pd` executable.
- `web.ui.accent`: use the built-in accent color.

Other empty values are treated as missing. The key reference below describes
each setting's behavior.

## Where changes are saved

The server writes a changed setting to the file that currently supplies it:
the matching drop-in, `server.yml` when that file supplies it, or
`server.yml` when only the built-in default applies. Credentials are written
only to `secrets.yml`. A secret an operator places in `server.yml` or a drop-in
is moved into `secrets.yml` at the next start, after a byte-for-byte backup of
the source file. Writes preserve the rest of the file, key order, and
comments, and replace it atomically. If the supplying file is read-only, the
change is refused with an error naming that file. Settings are never moved
between files, and the server never creates a drop-in.

## MCP and agent discovery

MCP and the generated `llms.txt` document are always available. MCP routes
use the existing Bearer authentication rules. The discovery document includes
endpoint metadata from OpenAPI and omits metrics and operator-only actions.

```yaml
output:
  # Optional; applies only on a TTY when NO_COLOR is unset.
  color: false
  # Optional; applies only on a capable TTY when NO_COLOR is unset.
  emoji: true
branding:
  content:
    about: ""
    privacy: ""
    terms: ""
page:
  contact:
    enabled: true
    captcha: simple
    captcha_site_key: ""
    captcha_secret_key: ""
    success_message: Thank you for your message. We'll respond soon.
    antispam:
      honeypot: true
      min_fill_seconds: 3
      max_age_seconds: 43200
      per_ip: 5
      per_email: 3
      global: 60
      window: 1h
      max_links: 10
      review_min_seconds: 2
      review_max_seconds: 900
      reject_markup: true
      blocked_words: []
      blocked_email_domains: []
      strikes: 3
      ban_hours: 24
      duplicate_window_hours: 24
  help:
    mcp: >-
      VidVeil searches across 27 registered video engines by default and streams results as they respond. Use searchVideos for a phrase, optionally with a bang such as !ph to target Pornhub; use listEngines to inspect engine availability, listBangs to discover shortcuts, and autocompleteBangs to find matching shortcuts or suggestions. For example: search for ocean sunsets with !ph, then compare the returned titles and source engines. Favorites are private owner resources; use a linked token for automation and never share a primary or operator token.
token:
  max_linked: 25
  cookie_max_age: 1y
  idle_purge_days: 0
web:
  llms:
    include_endpoints: true
    include_schemas: false
    custom_sections:
      - title: Integration
        content: "Use the documented API for integrations."
```

MCP is available at `/api/{api_version}/server/mcp`, `/api/mcp`, and `/mcp`.
The discovery file is available at `/.well-known/llms.txt` and `/llms.txt`.
`contact.general.email` and `contact.security.email` populate
the corresponding lines in the discovery file when set.
`web.reports.rate_limit_per_minute` and `web.reports.rate_limit_per_ip_burst`
set simultaneous per-IP weighted-window ceilings for browser Reporting API
requests across all report types. Their defaults are 60 per minute and 10 per
10 seconds; every request with a recognized route and supported report media
type counts against both limits.
`token` controls the active linked-token limit, sliding owner-cookie
lifetime, and optional idle-owner purge. When `idle_purge_days` is greater
than zero, the built-in daily scheduler removes tokens for owners with no
favorites and no token use during that period. Owners with favorites are
retained. The default value `0` disables purging.

Security data sources are configured in `server.d/security.yml`. NVD is
refreshed by the built-in scheduler from the JSON 2.0 data feeds; it does not
use an API key. Trivy database updates are optional and disabled by default.

GeoIP is always active and updates its databases through the built-in
scheduler. `geoip.presets` stores empty-by-default, operator-authored
country-code lists. To reuse one, copy its codes into `deny_countries` or
`allow_countries`; presets never apply automatically. Content restrictions
must remain empty because VidVeil has no durable, public,
user-addressable content records; transient search results are not eligible.
Country restrictions remain empty by default, and unavailable GeoIP data
applies no restrictions.
`geoip.unknown_behavior` controls requests whose successful lookup has no
country, independently of the country allowlist. `geoip.tor_behavior` applies
only when the request Host matches the active Tor hidden-service address; it
does not classify clearnet traffic from a Tor exit node.

```yaml
data:
  security_dir: "{data_dir}/security"
  cve:
    source: https://nvd.nist.gov/feeds/json/cve/2.0
  trivy:
    enabled: false
    source: ghcr.io/aquasecurity/trivy-db:2
```

NVD data is read from the JSON 2.0 data feeds; no NVD API key is used or
required. When Trivy updates are enabled, the server pulls the configured OCI
database artifact and refreshes it according to its embedded `NextUpdate`
metadata.
`page.help.mcp` is VidVeil-specific Markdown appended to the base guide
at `/server/help/mcp`; it defaults to the project guidance above and can be
edited in `server.d/pages.yml`.
`page.help.content` supplies the Markdown shown at `/server/help` and
returned by `GET /api/{api_version}/server/help`. Set one scalar for shared
content, or a language map; the server selects the exact request language,
then `default`, then the built-in help content.

```yaml
page:
  help:
    content:
      default: "Search VidVeil with a phrase or a bang such as `!ph`."
      fr: "Recherchez dans VidVeil avec une phrase ou un raccourci comme `!ph`."
```

## Minimal Example

If `server.port` is omitted, VidVeil selects a random unused port in the `64xxx` range on first run and saves it to `server.yml`.

```yaml
server:
  address: "[::]"
  port: "64893"
web:
  cors: "*"
```

HTTPS is active for a single port `443`, for the HTTPS port in dual-port mode,
or for any single port when `ssl.enabled` is true. In dual-port mode the first
port serves HTTP and the second always serves HTTPS, regardless of
`ssl.enabled`. An HTTPS listener must load a valid certificate or configure an
enabled Let's Encrypt issuer. HTTP-01 and TLS-ALPN-01 issue on the first TLS
handshake; DNS-01 obtains the certificate during startup. Startup fails when
neither a certificate nor an issuer is available, and never falls back to HTTP
or generates a self-signed certificate.

With dual ports such as `80,443`, the HTTP listener sends a `308 Permanent
Redirect` to the HTTPS listener, preserving the request method and body. It
uses its own request hostname or the resolved public hostname, never an untrusted
`Host` value. ACME challenge requests, loopback peers, and Tor or I2P requests
remain on HTTP; the HTTPS listener omits port `443` from redirect URLs.

`web.cors` accepts `"*"` (the default), `fqdn`, `remote`, comma-separated
HTTP(S) origins, or a mix of those values. An empty value disables CORS
headers. Credentials are enabled only for a specific allowed origin, never
with `*`. CORS preflight advertises the methods registered for the matched
route plus `OPTIONS`, allows the configured authentication headers, and
defaults to a 24-hour preflight cache. A preflight for an unmatched path returns
`404` without CORS headers.
`fqdn` resolves to the configured public domains, while `remote` allows the
request origin resolved from a trusted reverse proxy. Every list is additive:
explicit origins are included along with the `DOMAIN` entries and origins
learned from trusted reverse proxies.

Operator restores use compressed and expanded archive limits, plus entry-count
and path-length limits. Restore has no compression-ratio or per-file limit;
the configured expanded-size ceiling applies to the complete archive. The
defaults follow AI.md PART 21:

```yaml
restore:
  max_archive_size: "20GB"
  max_expanded_size: "50GB"
  max_files: 1000000
  max_path_length: 4096
```

`max_archive_size` and `max_expanded_size` accept bytes or binary `K`, `KB`,
`M`, `MB`, `G`, `GB`, `T`, or `TB` values. `max_files` and `max_path_length`
must be positive integers. Archives exceeding a limit are rejected and
partial extracted files are removed.

Set `update.cli_min_version` to require a minimum companion CLI version.
The value is returned by `/api/autodiscover`; an empty value disables the
minimum-version check.

The companion CLI updater checks `/api/autodiscover` and downloads platform
binaries from the server's local release directory. The operator or package
must provision the CLI binaries, `version.txt`, and `sha256.txt` in
`{data_dir}/cli/`; the server verifies each checksum before advertising or
serving a binary. By default downloads are public; private deployments can
require the configured operator token:

```yaml
# server.d/maintenance.yml
cli:
  binary_download:
    dir: "{data_dir}/cli"
    require_auth: false
```

When `require_auth` is `true`, `GET /api/{api_version}/cli/binaries/{filename}`
accepts the configured `server.token` only as `Authorization: Bearer {token}`.
Tokens in query parameters or alternate headers are ignored. No unversioned
download route is available.

## Remote Log Delivery

Remote log sinks are optional and disabled by default. Local files remain the
canonical log record. Each sink uses a bounded asynchronous queue, so remote
network delays do not hold up requests. A full queue drops the newest event,
increments the dropped-events metric, and writes a rate-limited warning locally
without forwarding that warning. Transient failures retry with bounded
exponential backoff. Credentials and configured secrets are redacted before
events are sent. Access, server, error, audit, and security events are forwarded
by default. Debug forwarding is off by default and can be enabled independently
for each sink with `metrics.loki.debug` or `log.syslog.forward_debug`. It only forwards debug events while
the application logger is producing them; application mode does not enable
forwarding by itself.

For Loki, set `metrics.loki.enabled` and a full `metrics.loki.url` ending in
`/loki/api/v1/push`. The sink sends JSON batches with nanosecond timestamps.
Labels must remain low-cardinality; request IDs, user IDs, IP addresses, and
paths are never labels. Optional tenant identity is sent in `X-Scope-OrgID`.
Choose `none`, `bearer`, or `basic` authentication. The bearer token, username,
and password are secrets stored only in `secrets.yml`, not in the URL. HTTPS is
recommended; HTTP is suitable only on a trusted network.

For remote syslog, configure `log.syslog.address` and choose `udp`, `tcp`, or
`tls`. Addresses may be a hostname, `hostname:port`, a bracketed IPv6 address with an
optional port, or an absolute Unix socket path. A missing network port defaults
to 514 for UDP/TCP or 6514 for TLS. UDP sends one RFC 5426 datagram per
message. TCP uses RFC 6587 octet-counting framing; TLS uses RFC 5425 over TCP.
Unix socket paths use datagrams for UDP and octet-counted streams for TCP; TLS
cannot use a Unix socket. Messages use RFC 5424. Plain UDP and TCP provide
neither confidentiality nor peer authentication. TLS verifies the peer by
default, requires TLS 1.2 or newer, and may use a custom CA and mutual TLS
client certificate. Relative TLS file paths resolve from `{config_dir}/ssl/`;
the resolved files must remain inside `{config_dir}` and must be regular files,
not symlinks. The client private key must have mode `0600`. Backups include
only referenced syslog TLS files and restore them to their configured paths,
with the private key restored as `0600`. Configure referenced TLS files on
the instance that uses them; backup restore places them at their configured
paths.

Metrics routes provide Prometheus and Grafana services plus the read-only Loki
delivery status resource at `/server/metrics/loki`. Each metrics service has
its own bearer token by default, including Loki status.

## Branding and SEO Images

Branding images accept local file paths or remote HTTPS URLs. The server stores
generated variants in its data directory and refreshes configured sources on
startup and daily by default. The internal scheduler uses its configured
default interval.

```yaml
branding:
  logo: /etc/apimgr/vidveil/logo.png
  favicon: https://assets.example.org/favicon.png
seo:
  og_image: https://assets.example.org/social-card.jpg
  sitemap:
    max_urls: 50000
    include_images: false
  feed:
    max_items: 50
    title: ""
```

Remote sources must use HTTPS, resolve only to public IP addresses, and return
PNG, JPEG, GIF, WebP, or icon content under 10 MiB. Generated PNG variants
include 200px and 50px logos, favicons at 16/32/48/180/192/512px, and a
1200×630 OpenGraph image. A failed refresh retains the last cached image;
without a cached custom image, templates use the embedded default asset.

The generated `/sitemap.xml` includes public pages and the Swagger/GraphQL
documentation. It omits visitor-specific preferences and favorites pages.
`seo.sitemap.max_urls` sets the per-file limit from 1 through the sitemap
protocol maximum of 50,000 URLs. When the allowed page count exceeds this
limit, `/sitemap.xml` returns an index and `/sitemap-{n}.xml` serves each
numbered file. A child route outside the current split returns 404.
`include_images` adds the configured OpenGraph image (or the embedded default
icon) to each listed page. The sitemap is always served and includes only
pages allowed by `web.robots.allow` and not denied by `web.robots.deny`.

`/feed.xml` (Atom 1.0) and `/rss.xml` (RSS 2.0) are always served. They list
recent search queries only after privacy filtering, retain at most
`seo.feed.max_items` entries in memory, and clear them on restart. Feeds
never include results, IP addresses, users, or sessions. Configure
`seo.feed.max_items` from 1 to 200 (default `50`) and optionally set
`seo.feed.title`; an empty title uses the configured branding title.
The Atom feed's top-level `updated` value is generated for each response;
entry `published` values use each search's creation time.

## Runtime Data Paths

- Docker config root: `/config/`
- Docker data root: `/data/`
- Docker logs: `/data/log/vidveil/server.log`
- VidVeil config file in Docker: `/config/vidveil/server.yml`
- VidVeil data root in Docker: `/data/vidveil/`

## Tor

The built-in Tor hidden service starts by default when a compatible `tor`
binary is available. Set `tor.enabled: false` to disable it; the server then
does not allocate a Tor backend port or write Tor configuration. The server
manages its own Tor data under the VidVeil data directory.
The onion address is private by default. Set `tor.expose: true` to
publish it in autodiscovery and health/help surfaces. Autodiscovery requests
received over Tor return an empty `urls` list and put the onion address only in
the dedicated `onion` field.

## I2P

The I2P eepsite is enabled by default in an application container and disabled
by default on bare-metal, VM, and system-container installs. Set `i2p.enabled`
in `server.yml` to override that default. `I2P_ENABLED` seeds `i2p.enabled`
only when the server creates its configuration for the first time; later starts
use the saved setting.
The server prefers a dedicated `i2pd` process and falls back to a reachable
SAM bridge. Its destination key is stored under the data directory and the
backend listener is loopback-only. The `.b32.i2p` address is private by default;
set `i2p.expose: true` to publish it in autodiscovery and health/help
surfaces. Tunnel lengths, quantities, signature type, bootstrap timeout, and
virtual port use the fixed values defined by the application and are not
configurable.

```yaml
i2p:
  # This example explicitly disables I2P; omit this key to use the
  # container-aware default (on in app containers, off elsewhere).
  enabled: false
  expose: false
  binary: ""
  sam_address: ""
```

Optional analytics is disabled when `tracking.type` is empty or `none`.
Supported types are `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`,
`umami`, `simple`, and `cloudflare`; provider-specific `id` and `url` formats
are validated at startup. Tracking runs only after visitor consent. Providers
that need configuration code use the same-origin `/server/tracking.js`
initializer; providers that do not need it load their external script alone.
Tracking is suppressed for Tor and I2P requests. The CSP adds the configured
provider origins without enabling inline scripts.

The public contact form is enabled by default and uses the built-in, single-use
arithmetic challenge. `page.contact.captcha` may select `recaptcha` or
`hcaptcha` when both provider keys are configured. The provider secret remains
server-side; Tor, I2P, and text-browser requests always use the built-in
challenge.

## Environment Variables

The server reads only the variables documented here and in its command help.
There is no generic `VIDVEIL_{SECTION}_{KEY}` override. Directory variables and
listener/mode/output variables apply at every start and are never saved. Setup
variables are read once on first run, seed configuration, and are ignored later.
An environment name explicitly referenced as `${NAME}` inside a configuration
value is resolved at each configuration load.

### Every-start variables

| Variable | Purpose |
|---|---|
| `NO_COLOR`, `TERM` | Terminal color and control-sequence behavior. |
| `DOMAIN`, `HOSTNAME` | Public hostname override and operating-system hostname fallback. |
| `PORT`, `LISTEN` | Listener port and address. Flags take precedence. |
| `MODE`, `DEBUG` | Application mode and independent debug flag. |
| `PID_FILE`, `TZ` | PID file path and process timezone. |
| `VIDVEIL_OUTPUT_COLOR`, `VIDVEIL_OUTPUT_EMOJI` | Server and companion binary terminal output. |
| `CONFIG_DIR`, `DATA_DIR`, `LOG_DIR`, `DATABASE_DIR`, `BACKUP_DIR`, `CACHE_DIR` | Runtime directory selection. Matching flags take precedence where available. |

`DATABASE_DIR` selects the SQLite directory; without it, the default is
`{data_dir}/db`, including in a container. The container image sets
`DATABASE_DIR=/data/db/sqlite`.

For CLI language detection only, `LANG` and `LC_ALL` provide the system-locale
fallback. They are not server configuration overrides and do not appear as a
source in the server's `--config` output.

### First-run variables

These variables seed a new installation only. Database and cache credentials
are stored in `secrets.yml` where applicable.

| Variable | Seeds |
|---|---|
| `APPLICATION_NAME`, `APPLICATION_TAGLINE` | `branding.title`, `branding.tagline` |
| `DATABASE_URL` | Database URL; credentials are stored in `secrets.yml`. |
| `DB_TYPE`, `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, `DB_TOKEN` | Separate database settings when `DATABASE_URL` is unset. Passwords and libSQL tokens are stored in `secrets.yml`. |
| `CACHE_URL` | Cache URL and any credentials. |
| `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, `CACHE_PASSWORD` | Separate cache settings when `CACHE_URL` is unset. |
| `I2P_ENABLED` | `i2p.enabled` |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_TLS` | `notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, and `notify.email.smtp_tls`. An unset `SMTP_HOST` leaves autodetection enabled. |
| `SMTP_PASSWORD` | `notify.email.smtp_password` in `secrets.yml`. |
| `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL` | Sender name and address. |

`DATABASE_URL` takes precedence over every `DB_*` variable; `CACHE_URL` takes
precedence over every `CACHE_*` variable. When a full URL is set alongside
separate values, those values are ignored with one warning naming the variables.
The URL scheme selects the database driver or cache type. `DATABASE_DRIVER` is
a deprecated alias for `DB_TYPE`; `DB_TYPE` wins if both are set and differ.

Database URLs support SQLite, libSQL/Turso, PostgreSQL, MySQL/MariaDB, and
Microsoft SQL Server. PostgreSQL also accepts its native libpq key-value
connection string, and SQL Server accepts its native ADO.NET `Key=Value`
connection string. Credentials in a connection string are stored in
`secrets.yml`; displayed connection strings redact passwords. Do not use
`jdbc:` URLs. With a remote database, a completed local SQLite mirror serves
reads and writes during an outage; journaled writes replay when the remote
returns. On first start, or whenever no complete mirror is available, the
server stays in database maintenance mode until the remote database is reachable.

With no database URL or database fields, the server uses SQLite at
`{db_dir}/server.db`. A SQLite file URL or absolute file path selects SQLite.
When using a remote machine or Unix socket in separate settings, specify `DB_TYPE`
so the server can select the intended driver.

### Command-scoped variables

`VIDVEIL_BACKUP_PASSWORD` and `VIDVEIL_BACKUP_PASSWORD_NEW` are read only by the
restore and backup-test commands as documented in the CLI reference. The updater
uses the internal `VIDVEIL_UPDATE_ATTEMPT` marker for one candidate process.
The CLI's configured language (`defaults.lang`) and `--lang` flag select the
`Accept-Language` header; `LANG` and `LC_ALL` are used only for automatic
language detection when no explicit language is configured.

## Upgrading

Earlier versions used `yaml.d/`. When `server.d/` does not exist and
`yaml.d/` does, startup renames the directory to `server.d/`. If both exist,
`server.d/` is used and `yaml.d/` is ignored with one warning. If the
configuration directory is read-only, the server reads the legacy directory
as `server.d/` and warns once. Legacy key names are renamed in place in the
file where they occur; before rewriting a file, the server saves a byte-for-
byte `.bak` copy beside it. A read-only file remains active with its legacy
settings for that run and is not rewritten.

The earlier `scheduler.log_rotation.compress` switch is migrated to
`log.compress` only when neither `log.compress` nor `log.audit.compress` is
set. An existing canonical value wins, and the audit override is never
converted into a global setting.

## Reference

**This is the one place that defines a configuration key.** Every key of `server.yml` is listed once below with its default and meaning; every other part of this spec points here and never redefines a default, so a value is read in one place only. A key not in these tables is unknown (ignored with the one warning of "Unset, empty and invalid values"). A default here and a default in a YAML example elsewhere must be equal; when they differ, this table wins and the example is wrong.

- Keys follow "Key Layout and Examples": up to four levels, short singular sections, a group for related settings, `_` only inside one setting's name.
- Secrets (`*.password`, `*.token`, `*.api_key`, `*_secret_key`,
  `security.encryption_key`, and every `ssl.letsencrypt.dns_credentials` value
  except the non-secret `DNSUPDATE_TSIG_FILE` path) belong in `secrets.yml`,
  which uses the same key paths. `DNSUPDATE_TSIG_FILE` stays in `server.yml`
  because startup reads that path before dropping root; the referenced
  credential file remains read-only.
- Client keys (`cli.yml`) are defined in "Client Configuration Key Reference" (PART 32), never in these tables; the SERVER's own `cli.binary_download.*` keys (the CLI distribution) are the `cli.*` section below.
- Reload: every key is live-reloadable except listener settings, directory settings, the database connection, and process-level `server.mode`, `server.daemonize`, `server.pid`, `log.audit.group`, and `log.audit.file`; these changes need a restart.

#### `server.*`: Server identity

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `server.port` | string | `{random}` | Yes | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it |
| `server.address` | string | `"[::]"` | Yes | Listen address; quote it, a bare `[::]` is a YAML list (default dual-stack) |
| `server.mode` | string | `production` | Yes | `production`, `development` or `debug` (explicit opt-in); fixed at startup, and `--maintenance mode` applies on the next start |
| `server.fqdn` | string | `{hostname}` | No | Hostname detected at first run, informational: `DOMAIN` fixes the public hostname |
| `server.api_version` | string | `v1` | No | API version prefix of `/api/{api_version}/` routes |
| `server.pid` | boolean | `true` | Yes | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | boolean | `false` | Yes | Detach from the terminal at start (a service manager is the normal way) |
| `server.baseurl` | string | `/` | No | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | string | `(generated)` | No | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |

#### `config.*`: Directories

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `config.dir` | string | `{config_dir}` | Yes | Accepted and ignored; `--config`, then `CONFIG_DIR`, then the platform default locates the file |

#### `data.*`: Directories

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `data.dir` | string | `{data_dir}` | Yes | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.cve.source` | string | `"https://nvd.nist.gov/feeds/json/cve/2.0"` | No | Base URL of the NVD JSON 2.0 data feeds |
| `data.trivy.enabled` | boolean | `false` | No | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.source` | string | `"ghcr.io/aquasecurity/trivy-db:2"` | No | Trivy database source (OCI layer, schema version 2) |

#### `cache.*`: Cache

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `cache.dir` | string | `{cache_dir}` | Yes | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `cache.type` | string | `memory` | No | `none`, `memory`, `valkey` or `redis`; valkey and redis use an external cache service |
| `cache.url` | string | `""` | No | Connection URL; when set it wins over `cache.host`, port, password and db |
| `cache.host` | string | `localhost` | No | Individual connection settings (alternative to url) |
| `cache.port` | integer | `6379` | No | Cache port |
| `cache.username` | string | `""` | No | ACL username (Redis 6+) |
| `cache.password` | string | `""` | No | Cache password (secret) |
| `cache.db` | integer | `0` | No | Cache database number |
| `cache.tls` | boolean | `false` | No | TLS settings (for secure connections) |
| `cache.tls_skip_verify` | boolean | `true` | No | true = accept any certificate (self-signed); setting `cache.tls_ca` verifies the certificate even when this key is true |
| `cache.tls_ca` | string | `""` | No | Private CA and client certificate |
| `cache.tls_cert` | string | `""` | No | Client certificate for TLS |
| `cache.tls_key` | string | `""` | No | Client key for TLS |
| `cache.pool_size` | integer | `10` | No | Connection pool |
| `cache.min_idle` | integer | `2` | No | Minimum idle connections |
| `cache.timeout` | string | `5s` | No | Operation timeout |
| `cache.prefix` | string | `"{project_name}:"` | No | Key prefix to avoid collisions (use unique prefix per app) |
| `cache.ttl` | string | `1h` | No | Default TTL |

#### `db.*`: Database

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `db.driver` | string | `sqlite` | Yes | `sqlite`, `libsql`, `postgres`, `mysql` (`mariadb`) or `mssql`; empty keeps the SQLite default (MongoDB is only a project-specific block, never `db.driver`) |
| `db.url` | string | `""` | Yes | Full connection URL or a supported native driver connection string; empty uses SQLite at `{db_dir}/server.db`; when set it wins over separate connection parameters; `${DATABASE_URL}` ties it to the environment |
| `db.token` | string | `""` | Yes | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
| `db.host` | string | `localhost` | Yes | Database address for remote drivers; ignored when `db.url` is set |
| `db.port` | string | `""` | Yes | Database port; empty uses the selected driver's default |
| `db.name` | string | `{project_name}` | Yes | Database name; ignored when `db.url` is set |
| `db.username` | string | `{project_name}` | Yes | Database user; ignored when `db.url` is set |
| `db.password` | string | `""` | Yes | Database password (secret, kept in `secrets.yml`); ignored when `db.url` is set |
| `db.sslmode` | string | `""` | Yes | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; PostgreSQL also reads `allow` as `prefer`; empty enables TLS only when the connection string requests it |
| `db.ssl_ca` | string | `""` | Yes | CA certificate path inside `{config_dir}/ssl`; verifies the database server certificate; ignored by libSQL |
| `db.ssl_cert` | string | `""` | Yes | Client certificate path inside `{config_dir}/ssl` for mutual TLS; ignored by libSQL |
| `db.ssl_key` | string | `""` | Yes | Client private-key path inside `{config_dir}/ssl` for mutual TLS; ignored by libSQL |
| `db.cache.path` | string | `{data_dir}/db/cache.db` | Yes | Local SQLite mirror file kept beside a remote primary database |
| `db.cache.sync_interval` | string | `30s` | Yes | How often the mirror pulls changes and attempts journal replay and recovery from the remote |
| `db.cache.max_age` | string | `1h` | Yes | Mirror age after which a read goes to the remote while it is reachable |
| `db.pool.max_open` | integer | `25` | Yes | Max open connections |
| `db.pool.max_idle` | integer | `5` | Yes | Max idle connections |
| `db.pool.max_lifetime` | string | `5m` | Yes | Max connection lifetime |
| `db.pool.max_idle_time` | string | `1m` | Yes | Max idle time before close |

#### `log.*`: Logging

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `log.dir` | string | `{log_dir}` | Yes | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `log.level` | string | `""` | No | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.access.type` | string | `apache` | No | Access log layout: `apache`, `nginx`, `json` or `custom` |
| `log.access.custom` | string | `""` | No | Access log format used only when `log.access.type` is `custom`; overrides `log.custom` |
| `log.access.file` | string | `access.log` | No | Access log file name inside `log.dir` |
| `log.error.file` | string | `error.log` | No | Error log file name inside `log.dir` |
| `log.custom` | string | `""` | No | Fallback format for the access log only when `log.access.type` is `custom`; `log.access.custom` takes precedence. If both are empty, access logs use Apache layout and warn once. Other log kinds ignore a `custom` type, warn once per kind, and retain their configured default format |
| `log.rotate` | string | `weekly,50MB` | No | Rotation policy for every log: `{daily\|weekly\|monthly}[,{size}]` |
| `log.keep` | string | `none` | No | Rotated files kept; `none` keeps what the rotation policy leaves |
| `log.compress` | boolean | `false` | No | Gzip rotated files for every log kind; `log.audit.compress` is the only per-kind override |
| `log.audit.compress` | string | `""` | No | `true` or `false` overrides global compression for the audit log; empty inherits `log.compress` |
| `log.access.rotate` | string | `monthly` | No | Rotation policy of the access log, overriding `log.rotate` |
| `log.server.type` | string | `text` | No | Server log format |
| `log.error.type` | string | `text` | No | Error log format |
| `log.audit.enabled` | boolean | `true` | No | Write the audit log |
| `log.audit.type` | string | `json` | No | Audit log format |
| `log.audit.rotate` | string | `daily` | No | Rotation policy of the audit log |
| `log.security.type` | string | `fail2ban` | No | Security log format |
| `log.debug.enabled` | boolean | `false` | No | Debug log has an enabled flag since it's for troubleshooting only |
| `log.debug.type` | string | `text` | No | Debug log format |
| `log.protocol.{service_id}.{log_id}.file` | string | service-conventional filename | No | Safe basename inside the log directory for a declared non-HTTP service stream |
| `log.protocol.{service_id}.{log_id}.type` | string | service format default | No | Format selected from the formats declared for that service stream |
| `log.syslog.enabled` | boolean | `false` | No | requires a valid address when enabled |
| `log.syslog.forward_debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `log.syslog.address` | string | `""` | No | Syslog target: hostname, `hostname:port`, bracketed IPv6 address, or absolute Unix socket path; an omitted network port uses the transport default; empty = no syslog |
| `log.syslog.transport` | string | `udp` | No | `udp`, `tcp` or `tls` |
| `log.syslog.app_name` | string | `"{project_name}"` | No | Syslog APP-NAME |
| `log.syslog.facility` | string | `user` | No | Syslog facility |
| `log.syslog.tls_verify_peer` | boolean | `true` | No | Verify the syslog server certificate (TLS only) |
| `log.syslog.tls_ca_file` | string | `""` | No | CA bundle for the syslog server |
| `log.syslog.tls_client_cert_file` | string | `""` | No | Client certificate for mutual TLS to syslog |
| `log.syslog.tls_client_key_file` | string | `""` | No | Client key for mutual TLS to syslog |
| `log.audit.file` | string | `audit.log` | Yes | Audit log file name inside `log.dir` |
| `log.audit.keep` | string | `none` | No | none, N, Nd, Nw, Nm |
| `log.audit.group` | string | `""` | Yes | System mode: an existing group that may read the audit log; empty = none |
| `log.audit.include_user_agent` | boolean | `true` | No | Add the User-Agent to audit entries |

#### `metrics.*`: Metrics and Loki

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `metrics.loki.url` | string | `""` | No | Loki push URL; empty = no Loki forwarding |
| `metrics.loki.token.push` | string | `""` | No | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metrics.loki.token.pull` | string | `""` | No | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metrics.loki.enabled` | boolean | `false` | No | Forward logs to Loki; requires a valid `metrics.loki.url` |
| `metrics.loki.debug` | boolean | `false` | No | true also forwards the debug stream to this sink only |
| `metrics.loki.tenant` | string | `""` | No | Loki tenant ID (`X-Scope-OrgID`) |
| `metrics.loki.username` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.password` | string | `""` | No | secret for Basic authentication |
| `metrics.loki.environment` | string | `""` | No | Value of the `environment` label |
| `metrics.enabled` | boolean | `true` | No | Serve the metrics endpoint |
| `metrics.root.enabled` | boolean | `true` | No | Also serve metrics at the root path |
| `metrics.allow_unauthenticated` | boolean | `false` | No | Skip metrics token checks, for firewalled internal networks only |
| `metrics.prometheus.token` | string | `""` | No | Per-service bearer tokens - generated into secrets.yml when unset |
| `metrics.grafana.token` | string | `""` | No | Bearer token for Grafana scrapes (secret) |
| `metrics.include_system` | boolean | `true` | No | Include system metrics (CPU, memory, disk) |
| `metrics.include_runtime` | boolean | `true` | No | Include runtime metrics |
| `metrics.duration_buckets` | array | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | No | Histogram buckets for request duration (seconds) |
| `metrics.size_buckets` | array | `[100, 1000, 10000, 100000, 1000000, 10000000]` | No | Histogram buckets for request size (bytes) |

#### `output.*`: Terminal output

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `output.color` | string or boolean | `auto` | No | `auto` or a truthy/falsey value; terminal capability and `NO_COLOR` still apply |
| `output.emoji` | boolean | unset | No | Truthy or falsey forces emojis on or off; unset is automatic |

#### `ssl.*`: TLS

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `ssl.enabled` | boolean | `false` | Yes | Force HTTPS for a single non-443 port; port `443` and the second port in dual-port mode always serve HTTPS |
| `ssl.letsencrypt.enabled` | boolean | `false` | No | Obtain and renew certificates from Let's Encrypt |
| `ssl.cert` | string | `""` | Yes | Manual certificate path; when set and loadable, it overrides certificate auto-detection and is never auto-renewed |
| `ssl.key` | string | `""` | Yes | Optional manual key path; empty means the key is in `ssl.cert`; a key without a certificate is ignored with a warning, and an unloadable pair falls back to certificate auto-detection |
| `ssl.min_version` | string | `"TLS1.2"` | Yes | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | string | `""` | No | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | string | `http-01` | No | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | boolean | `false` | No | Use staging server for testing |
| `ssl.letsencrypt.domains` | array | `[]` | No | Certificate domains |
| `ssl.letsencrypt.dns_provider` | string | `""` | No | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns_credentials` | object | `{}` | No | Provider credentials as `KEY: value` pairs; credentials are secrets except `DNSUPDATE_TSIG_FILE`, whose path stays in `server.yml` and resolves relative paths under `ssl/` |

#### `limit.*`: Limits

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `limit.read.requests` | integer | `120` | No | per minute per IP (per token when authenticated) |
| `limit.read.window` | integer | `60` | No | Window in seconds of the `read` class |
| `limit.write.requests` | integer | `10` | No | per minute per IP (per token when authenticated) |
| `limit.write.window` | integer | `60` | No | Window in seconds of the `write` class |
| `limit.health.requests` | integer | `120` | No | per minute per IP (per token when authenticated) (health/status endpoints) |
| `limit.health.window` | integer | `60` | No | Window in seconds of the `health` class |
| `limit.strict.requests` | integer | `10` | No | Token issue, reveal, rotate and revoke: requests per window |
| `limit.strict.window` | integer | `900` | No | Window in seconds of the `strict` class |
| `limit.auth_failures.requests` | integer | `5` | No | Failed authentications per IP before all requests from that IP, including valid tokens, are locked out |
| `limit.auth_failures.window` | integer | `900` | No | Window in seconds of the `auth_failures` class |
| `limit.auth_failures.prefix_requests` | integer | `20` | No | Failed comparisons against one existing token prefix across all IPs; valid tokens are never blocked |
| `limit.auth_failures.global_requests` | integer | `1000` | No | Failed authentications server-wide; valid tokens are never blocked |
| `limit.global_burst` | integer | `240` | No | per minute per IP (per token when authenticated) (absolute ceiling across all endpoint types) |
| `limit.max_body_size` | string | `10MB` | No | Largest accepted request body |
| `limit.max_active_requests` | integer | CPU-scaled | No | Optional override; when omitted, `max(32, min(4096, logical CPUs × 64))` |
| `limit.read_timeout` | string | `30s` | No | HTTP read timeout |
| `limit.write_timeout` | string | `30s` | No | HTTP write timeout |
| `limit.idle_timeout` | string | `120s` | No | HTTP keep-alive idle timeout |

Read, write and idle timeouts update on a live configuration reload. New
connections use the refreshed values; requests already in progress finish with
the timeout values from when their connection was accepted.

#### `compression.*`: Compression

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `compression.enabled` | boolean | `true` | No | Compress responses (gzip, brotli) when the client accepts it |
| `compression.level` | integer | `5` | No | Compression level 1-9 |
| `compression.types` | array | `[text/html, text/css, text/javascript, application/json, application/xml]` | No | MIME types to compress |

#### `web.*`: Web

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `web.cors` | string | `"*"` | No | `*` (default: origin resolution continues), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.hsts.enabled` | boolean | `true` | No | Send the `Strict-Transport-Security` header |
| `web.hsts.max_age_seconds` | integer | `63072000` | No | HSTS lifetime in seconds (2 years, preload-list eligible) |
| `web.hsts.include_subdomains` | boolean | `true` | No | Add `includeSubDomains` to the HSTS header |
| `web.hsts.preload` | boolean | `true` | No | Add `preload` to the HSTS header |
| `web.reports.rate_limit_per_minute` | integer | `60` | No | Public reports endpoints: refill rate per IP |
| `web.reports.rate_limit_per_ip_burst` | integer | `10` | No | Token-bucket capacity per IP |
| `web.headers.coop` | string | `"unsafe-none"` | No | Modern / privacy / cross-origin headers — see subsections below |
| `web.headers.coep` | string | `"unsafe-none"` | No | Cross-Origin-Embedder-Policy |
| `web.headers.corp` | string | `"cross-origin"` | No | Cross-Origin-Resource-Policy |
| `web.headers.origin_agent_cluster` | boolean | `true` | No | Send the `Origin-Agent-Cluster` header |
| `web.headers.cross_domain_policies` | string | `"none"` | No | X-Permitted-Cross-Domain-Policies |
| `web.headers.dns_prefetch_control` | string | `""` | No | "" = omit (browser default) |
| `web.headers.honor_sec_gpc` | boolean | `true` | No | Honor `Sec-GPC: 1` as an opt-out; suppress non-essential cookies, personalization, and behavioral tracking for that request |
| `web.headers.honor_dnt` | boolean | `false` | No | Honor `DNT: 1` with the same opt-out behavior when enabled; off by default |
| `web.headers.sec_fetch_validation` | boolean | `true` | No | Reject cross-site state-changing requests on frontend routes only (a CSRF defense layer) |
| `web.headers.server_timing_in_debug_only` | boolean | `true` | No | Outside production, `true` limits Server-Timing to debug mode, which reports `db`, `render`, and `total`; production never emits this header |
| `web.headers.clear_site_data_on_consent_withdrawal` | boolean | `true` | No | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | boolean | `false` | No | set true to also reload SPA tabs on logout |
| `web.headers.nel_enabled` | boolean | `true` | No | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | integer | `2592000` | No | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | boolean | `true` | No | NEL covers subdomains |
| `web.headers.nel_sample_rate` | number | `1.0` | No | 0.0..1.0 — sample failures to control volume |
| `web.csp.enabled` | boolean | `true` | No | Send the `Content-Security-Policy` header |
| `web.csp.mode` | string | `enforce` | No | enforce \| report-only |
| `web.csp.reports_enabled` | boolean | `true` | No | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | number | `1.0` | No | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | string | `- / - /api` | No | `robots.txt` Allow lines |
| `web.robots.deny` | array | `[]` | No | `robots.txt` Disallow lines |
| `web.security.report_url` | string | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | No | Primary contact — GitHub private vulnerability reporting |
| `web.security.keyservers` | string | `- keys.openpgp.org` | No | PGP keyservers the security key is published to |
| `web.security.expires` | string | `"{1year}"` | No | Auto-calculated 1 year from generation |
| `web.llms.include_endpoints` | boolean | `true` | No | Auto-generate endpoint list from routes |
| `web.llms.include_schemas` | boolean | `false` | No | Include request/response schemas (verbose) |
| `web.llms.custom_sections` | array | `[]` | No | Sections appended after the generated ones, in this order |
| `web.custom_domains.enabled` | boolean | `true` | No | Accept public host names only when DNS resolves to this server |
| `web.custom_domains.max` | integer | `50` | No | Maximum accepted custom host names; `0` is unlimited |
| `web.ui.theme` | string | `dark` | No | Default theme for visitors without a theme cookie |
| `web.ui.accent` | string | `""` | No | Brand color `#RRGGBB`; empty = built-in |
| `web.announcements.enabled` | boolean | `true` | No | Show announcement banners |
| `web.announcements.messages` | array | `[]` | No | List of announcement messages |
| `web.csrf.enabled` | boolean | `true` | No | CSRF protection; disable only for an API-only deployment with no browser forms |
| `web.csrf.secure` | string | `auto` | No | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.csrf.exempt_paths` | array | `[]` | No | Frontend paths exempt from CSRF (globs); `/api/**` never needs one |
| `web.headers.clear_site_data_on_token_revocation` | boolean | `true` | No | Send `Clear-Site-Data` when a token is revoked |
| `web.security.policy` | string | `""` | No | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |

#### `security.*`: Security

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `security.encryption_key` | string | `""` | No | Base64-encoded 32-byte AES-256-GCM key; generated in `secrets.yml` at first run when empty (secret) |
| `security.encryption_key_version` | integer | `1` | No | At-rest encryption key version; incremented on rotation and stored beside the key in `secrets.yml` |
| `security.blocklists.enabled` | boolean | `true` | No | Master enable/disable for all blocklist enforcement |
| `security.blocklists.extra_sources` | array | `[]` | No | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | array | `[]` | No | IPs and CIDR ranges that bypass blocklists and country blocking; example entries are illustrative, not defaults |
| `security.reports.retention_days` | integer | `365` | No | Days closed security reports are kept |
| `security.blocked_ips` | array | `[]` | No | Permanent IP and CIDR blocks, applied at startup and config reload (list); new blocks are audited and can send the `security_alert` email when `notify.email.events_ip_blocked` is enabled |

#### `restore.*`: Restore

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `restore.max_archive_size` | string | `20GB` | No | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | string | `50GB` | No | Largest total size of the expanded base plus incremental |
| `restore.max_files` | integer | `1000000` | No | Most entries in the expansion |
| `restore.max_path_length` | integer | `4096` | No | Longest entry path in bytes |

#### `proxy.*`: Proxy

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `proxy.trusted` | array | `[]` | No | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | string | `auto` | No | Header that carries the client IP |

#### `url_detection.*`: URL detection

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `url_detection.learning` | boolean | `true` | No when live reload is enabled | Enable smart domain learning |
| `url_detection.min_samples` | integer | `3` | No when live reload is enabled | Trusted-proxy requests before a learned hostname counts |
| `url_detection.sample_window` | string | `5m` | No when live reload is enabled | Time window for pattern analysis (duration) |
| `url_detection.log_changes` | boolean | `true` | No when live reload is enabled | Log domain changes to application log |
| `url_detection.live_reload` | boolean | `true` | No | Allow live reload without restart |

When `url_detection.live_reload` is `false`, changes to the other URL detection settings are held until the server restarts. Setting it back to `true` applies the current values on the next configuration reload.

#### `token.*`: Tokens

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `token.cookie_max_age` | string | `1y` | No | Owner cookie lifetime; sliding, refreshed on use |
| `token.idle_purge_days` | integer | `0` | No | Delete owners with no resources after this many idle days; 0 = never |
| `token.max_linked` | integer | `25` | No | Most active linked tokens per owner |

#### `notify.*`: Notifications

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `notify.email.smtp_host` | string | `""` | No | SMTP server name; empty autodetects a local server |
| `notify.email.smtp_port` | integer | `587` | No | SMTP port |
| `notify.email.smtp_username` | string | `""` | No | SMTP user |
| `notify.email.smtp_password` | string | `""` | No | SMTP password (secret) |
| `notify.email.smtp_tls` | string | `auto` | No | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from_name` | string | `""` | No | Sender name; empty = the application title |
| `notify.email.from_email` | string | `""` | No | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | string | `""` | No | Reply-To address of outgoing e-mail; empty = none |
| `notify.database_error.enabled` | boolean | `true` | No | Notify on repeated database errors |
| `notify.database_error.failures` | integer | `3` | No | Failures before notifying |
| `notify.database_error.repeat` | string | `24h` | No | Minimum time between repeats |
| `notify.disk_low.enabled` | boolean | `true` | No | Notify when free disk space is low |
| `notify.disk_low.threshold_percent` | integer | `85` | No | Used-space percent that triggers it |
| `notify.disk_low.repeat` | string | `24h` | No | Minimum time between repeats |
| `notify.webui.position` | string | `top-right` | No | Toast position |
| `notify.webui.duration` | integer | `3` | No | Success and info toast seconds (0 = manual) |
| `notify.webui.warning_duration` | integer | `5` | No | Warning toast seconds (0 = manual) |
| `notify.email.events_startup` | boolean | `false` | No | E-mail on startup |
| `notify.email.events_shutdown` | boolean | `false` | No | E-mail on shutdown |
| `notify.email.events_backup_complete` | boolean | `false` | No | Optional e-mail after a successful backup; includes the archive filename and size |
| `notify.email.events_backup_failed` | boolean | `true` | No | E-mail on backup failed |
| `notify.email.events_ssl_expiring` | boolean | `true` | No | E-mail at 7, 3, and 1 days before expiry; 30- and 14-day milestones are log-only |
| `notify.email.events_ssl_renewed` | boolean | `false` | No | E-mail on ssl renewed |
| `notify.email.events_ssl_renewal_failed` | boolean | `true` | No | E-mail on ssl renewal failed |
| `notify.email.events_security_alert` | boolean | `true` | No | E-mail on security alerts; automatic abuse-detection alerts always send independently of this switch |
| `notify.email.events_scheduler_error` | boolean | `true` | No | E-mail on scheduler error |
| `notify.email.events_update_available` | boolean | `false` | No | E-mail on update available |
| `notify.email.events_update_installed` | boolean | `true` | No | E-mail on update installed |
| `notify.email.events_update_failed` | boolean | `true` | No | E-mail on update failed |
| `notify.email.events_update_staged` | boolean | `true` | No | E-mail on update staged |
| `notify.email.events_ip_blocked` | boolean | `false` | No | E-mail on configured or manual IP blocks through `security_alert`; automatic abuse-detection alerts always send |

Operator e-mails go to `contact.admin.email`. They are sent only while the SMTP
transport is available. A delivery failure is logged and is not queued for a
later retry. Accepted security reports remain stored if their notification
e-mail cannot be delivered.

#### `contact.*`: Contacts

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `contact.admin.email` | string | `"webmaster@{fqdn}"` | No | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks_telegram` | string | `""` | No | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks_discord` | string | `""` | No | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks_slack` | string | `""` | No | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks_generic` | string | `""` | No | Generic webhook URL for admin contact messages |
| `contact.security.email` | string | `"security@{fqdn}"` | No | RFC 2142 standard role mailbox |
| `contact.security.webhooks_telegram` | string | `""` | No | Telegram webhook URL for security contact messages |
| `contact.security.webhooks_discord` | string | `""` | No | Discord webhook URL for security contact messages |
| `contact.security.webhooks_slack` | string | `""` | No | Slack webhook URL for security contact messages |
| `contact.security.webhooks_generic` | string | `""` | No | Generic webhook URL for security contact messages |
| `contact.abuse.email` | string | `""` | No | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks_telegram` | string | `""` | No | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks_discord` | string | `""` | No | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks_slack` | string | `""` | No | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks_generic` | string | `""` | No | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | string | `""` | No | Data protection officer name |
| `contact.dpo.email` | string | `""` | No | Data protection officer e-mail |
| `contact.general.email` | string | `""` | No | General contact e-mail; empty = none |
| `contact.general.webhooks_telegram` | string | `""` | No | Telegram webhook URL for general contact messages |
| `contact.general.webhooks_discord` | string | `""` | No | Discord webhook URL for general contact messages |
| `contact.general.webhooks_slack` | string | `""` | No | Slack webhook URL for general contact messages |
| `contact.general.webhooks_generic` | string | `""` | No | Generic webhook URL for general contact messages |

#### `scheduler.*`: Scheduler

Schedules accept five-field cron expressions, `@hourly`, `@daily`, `@weekly`,
`@monthly`, or `@every` durations of at least 10 seconds. The scheduler rejects
shorter `@every` intervals to prevent busy loops.

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `scheduler.geoip_update.enabled` | boolean | `true` | No | Run the geoip update task |
| `scheduler.geoip_update.schedule` | string | `random minute on Sunday from 03:00 to 05:59, saved at first run ("Randomized start time")` | No | Cron expression or `@every {duration}` |
| `scheduler.geoip_update.retry_on_fail` | boolean | `true` | No | Retry the geoip update task after a failure |
| `scheduler.geoip_update.retry_delay` | string | `1h` | No | Wait before the retry |
| `scheduler.blocklist_update.enabled` | boolean | `true` | No | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | No | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.retry_on_fail` | boolean | `true` | No | Retry the blocklist update task after a failure |
| `scheduler.blocklist_update.retry_delay` | string | `1h` | No | Wait before the retry |
| `scheduler.cve_update.enabled` | boolean | `true` | No | Run the cve update task |
| `scheduler.cve_update.schedule` | string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | No | Cron expression or `@every {duration}` |
| `scheduler.cve_update.retry_on_fail` | boolean | `true` | No | Retry the cve update task after a failure |
| `scheduler.cve_update.retry_delay` | string | `5m` | No | Wait before the retry |
| `scheduler.log_rotation.enabled` | boolean | `true` | No | Run the log rotation task |
| `scheduler.log_rotation.schedule` | string | `"0 0 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.token_cleanup.enabled` | boolean | `true` | No | Run the token cleanup task |
| `scheduler.token_cleanup.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | boolean | `true` | No | Run the backup daily task |
| `scheduler.backup_daily.schedule` | string | `"0 2 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ssl_renewal.enabled` | boolean | `true` | No | Run the ssl renewal task |
| `scheduler.ssl_renewal.schedule` | string | `"0 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.healthcheck_self.enabled` | boolean | `true` | No | Run the healthcheck self task |
| `scheduler.healthcheck_self.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.tor_health.enabled` | boolean | `true` | No | Run the tor health task |
| `scheduler.tor_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.timezone` | string | `America/New_York` | No | Timezone of scheduled tasks |
| `scheduler.catch_up_window` | string | `1h` | No | Catch-up window |
| `scheduler.cookie_key_rotation.schedule` | string | `"20 3 * * *"` | No | Required task; checks daily whether `cookie_signing_key` is at least 90 days old, retaining the previous key for seven days. The schedule can be changed, but the task cannot be disabled. |
| `scheduler.update_check.schedule` | string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | No | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | boolean | `true` | No | Run the update check task |
| `scheduler.public_ip_refresh.schedule` | string | `"@every 12h"` | No | Cron expression or `@every {duration}` |
| `scheduler.public_ip_refresh.enabled` | boolean | `true` | No | Run the public ip refresh task |
| `scheduler.keyserver_retry.schedule` | string | `"@every 15m"` | No | Cron expression or `@every {duration}` |
| `scheduler.keyserver_retry.enabled` | boolean | `true` | No | Run the keyserver retry task |
| `scheduler.backup_hourly.schedule` | string | `"@hourly"` | No | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | boolean | `false` | No | Run the backup hourly task |
| `scheduler.database_check.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.disk_check.schedule` | string | `"@every 5m"` | No | Cron expression or `@every {duration}` |
| `scheduler.security_cleanup.enabled` | boolean | `true` | No | Run the security cleanup task |
| `scheduler.security_cleanup.schedule` | string | `"30 3 * * *"` | No | Cron expression or `@every {duration}` |
| `scheduler.ip_block_cleanup.enabled` | boolean | `true` | No | Run the IP block cleanup task |
| `scheduler.ip_block_cleanup.schedule` | string | `"@every 1m"` | No | Cron expression or `@every {duration}` |
| `scheduler.health_probe.enabled` | boolean | `true` | No | Run the health probe task |
| `scheduler.health_probe.schedule` | string | `"@every 30s"` | No | Cron expression or `@every {duration}` |
| `scheduler.i2p_health.enabled` | boolean | `true` | No | Run the I2P health task |
| `scheduler.i2p_health.schedule` | string | `"@every 10m"` | No | Cron expression or `@every {duration}` |
| `scheduler.database_check.enabled` | boolean | `true` | No | Run the database check task |
| `scheduler.disk_check.enabled` | boolean | `true` | No | Run the disk check task |

#### `maintenance.*`: Maintenance

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `maintenance.self_healing.retry_interval` | string | `30s` | No | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | integer | `0` | No | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | integer | `90` | No | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | integer | `7` | No | Days of logs kept by cleanup |
| `maintenance.notify.on_enter` | boolean | `true` | No | Notify when maintenance mode starts |
| `maintenance.notify.on_exit` | boolean | `true` | No | Send `maintenance_recovered` when maintenance ends, with its cause, recovery time, and current healthy/degraded status; the exit is audited even when disabled |

#### `backup.*`: Backup

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `backup.dir` | string | `{backup_dir}` | Yes | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.encryption.password` | string | `""` | No | Backup password (secret, kept in `secrets.yml`); when set, backups are encrypted with it |
| `backup.encryption.enabled` | boolean | `false` | No | Derived and read-only; `true` exactly when a backup password is set |
| `backup.retention.max_backups` | integer | `1` | No | Most backups kept (1-365) |
| `backup.retention.keep_weekly` | integer | `0` | No | Weekly backups kept (0-52) |
| `backup.retention.keep_monthly` | integer | `0` | No | Monthly backups kept (0-12) |
| `backup.retention.keep_yearly` | integer | `0` | No | Yearly backups kept (0-10) |
| `backup.retention.max_total_size` | string | `"10%"` | No | Hard cap on the total size of all backups |

#### `cli.*`: CLI distribution

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `cli.binary_download.dir` | string | `{data_dir}/cli` | Yes | Directory holding the release files the server distributes (a directory: a change needs a restart) |
| `cli.binary_download.require_auth` | boolean | `false` | No | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |

#### `update.*`: Updates

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `update.branch` | string | `stable` | No | Release channel |
| `update.auto_install` | boolean | `false` | No | Install updates the update check finds (false: notify only) |
| `update.defer_days` | integer | `0` | No | Adopt a release only after it is this many days old (0-365) |
| `update.cli_min_version` | string | `""` | No | Lowest CLI version the server accepts; empty = no minimum |

#### `tor.*`: Tor

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `tor.enabled` | boolean | `true` | No | Truthy or falsy: start the hidden service when the `tor` binary exists; false never starts Tor |
| `tor.contact_email` | string | `""` | No | E-mail shown on Tor responses; empty = none |
| `tor.binary` | string | `""` | No | Path to Tor binary (auto-detected if empty) Leave empty for auto-detection (recommended) |
| `tor.expose` | boolean | `false` | No | Publish the `.onion` address in `/api/autodiscover` |
| `tor.use_network` | boolean | `false` | No | Send outbound requests through Tor |

#### `i2p.*`: I2P

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `i2p.enabled` | boolean | `false` | No | Truthy or falsy; the default is true in an application container and false elsewhere |
| `i2p.expose` | boolean | `false` | No | Publish the `.b32.i2p` address in `/api/autodiscover` |
| `i2p.binary` | string | `""` | No | Path of `i2pd`; empty = detect |
| `i2p.sam_address` | string | `""` | No | External SAM bridge address in `hostname:port` form, used only when no `i2pd` binary exists |

#### `geoip.*`: GeoIP

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `geoip.deny_countries` | array | `[]` | No | Block these ISO country codes |
| `geoip.allow_countries` | array | `[]` | No | Allow only these ISO country codes (wins over deny) |
| `geoip.unknown_behavior` | string | `allow` | No | `allow` or `block` requests whose successful lookup finds no country; independent of the country allowlist |
| `geoip.tor_behavior` | string | `allow` | No | `allow` or `block` Tor requests, classified only when Host matches the active hidden-service address; never inferred from an exit-node IP |
| `geoip.content_restrictions` | object | `{}` | No | Map of ISO country codes or `UNKNOWN`/`TOR` selectors to stable content IDs; this project has no eligible content records, so the effective map stays empty |
| `geoip.presets` | object | `{}` | No | Named country lists reused in allow and deny |

#### `privacy.*`: Privacy

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `privacy.data.sold` | boolean | `false` | No | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | boolean | `true` | No | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | array | `[{condition: analytics, when: "Tracking configured (tracking.type set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | No | Conditions under which data may be shared with third parties |
| `privacy.retention.period` | string or language map | `""` | No | How long user data is kept; empty uses the translated built-in privacy text |
| `privacy.retention.export_available` | boolean | `true` | No | Can users export their data? |
| `privacy.retention.deletion_available` | boolean | `true` | No | Can owners delete resources attached to their owner token? |
| `privacy.consent.show_until_acknowledged` | boolean | `true` | No | Show the banner until the visitor acts |
| `privacy.consent.message` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | No | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_if_sold` | string | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | No | Banner message when `privacy.data.sold` is `true` (dynamic) |
| `privacy.consent.policy_text` | string | `"Privacy Policy"` | No | Privacy policy link |
| `privacy.consent.policy_url` | string | `"/server/privacy"` | No | Privacy policy URL |
| `privacy.consent.policy_version` | string | `"1"` | No | Policy version recorded with every consent event |
| `privacy.consent.buttons_decline` | string | `"Decline"` | No | Decline button text |
| `privacy.consent.buttons_accept` | string | `"I Agree"` | No | Accept button text |
| `privacy.consent.show_preferences` | boolean | `true` | No | Show "Manage Preferences" link for granular control |
| `privacy.consent.preferences_text` | string | `"Manage Preferences"` | No | Preferences link text |
| `privacy.cookies.preferences_enabled` | boolean | `true` | No | Offer the preferences cookie category |
| `privacy.cookies.analytics_enabled` | boolean | `true` | No | Offer the analytics cookie category |
| `privacy.third_party.services` | array | `[]` | No | Third-party services declared to visitors (list) |

`privacy.retention.period` accepts one string for every language or a language
map with an optional `default` value. An empty string or an unmatched map uses
the translated built-in retention text. Empty consent labels and messages use
their translated built-in strings. Essential cookies are fixed and are not a
configuration key; only the optional preferences and analytics categories can
be offered or hidden.

#### `compliance.*`: Compliance

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `compliance.gdpr` | boolean | `false` | No | All disabled by default - enable individually |
| `compliance.ccpa` | boolean | `false` | No | Declare CCPA compliance |
| `compliance.hipaa` | boolean | `false` | No | Declare HIPAA compliance |
| `compliance.soc2` | boolean | `false` | No | Declare SOC2 compliance |
| `compliance.pci_dss` | boolean | `false` | No | Declare PCI_DSS compliance |
| `compliance.iso27001` | boolean | `false` | No | Declare ISO27001 compliance |
| `compliance.fedramp` | boolean | `false` | No | Declare FEDRAMP compliance |
| `compliance.lgpd` | boolean | `false` | No | Declare LGPD compliance |
| `compliance.pipeda` | boolean | `false` | No | Declare PIPEDA compliance |
| `compliance.appi` | boolean | `false` | No | Declare APPI compliance |
| `compliance.pdpa` | boolean | `false` | No | Declare PDPA compliance |

#### `tracking.*`: Tracking

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `tracking.type` | string | `""` | No | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `tracking.id` | string | `""` | No | Tracking/Site ID (format depends on type) |
| `tracking.url` | string | `""` | No | Operator-managed analytics URL (required for matomo, piwik, owa, umami) |

#### `third_party.*`: Third-party services

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `third_party.maps.enabled` | boolean | `false` | No | The project's source sets the default |
| `third_party.maps.provider` | string | `openstreetmap` | No | openstreetmap or custom |
| `third_party.maps.tile_url` | string | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | No | Map tile URL template |
| `third_party.maps.attribution` | string | `"© OpenStreetMap contributors"` | No | Map attribution text |
| `third_party.maps.proxy` | boolean | `false` | No | `true`: the server fetches the tiles and no browser contacts the provider (required for Tor and I2P visitors) |
| `third_party.maps.geocoder_url` | string | `"https://nominatim.openstreetmap.org"` | No | Geocoder URL |

#### `branding.*`: Branding

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `branding.title` | string | `{app_name}` | No | Display name from IDEA.md `app_name`; this project's configured value is `vidveil` |
| `branding.tagline` | string | `""` | No | Short slogan: one string, or a map of language tag to string |
| `branding.description` | string | `""` | No | Longer description for SEO/about |
| `branding.favicon` | string | `""` | No | https URL, data |
| `branding.logo` | string | `""` | No | https URL, data |
| `branding.content.{name}.format` | string | `md` | No | `md`, `html` or `txt`; `header` and `footer` accept `html` only; `{name}` is `header`, `about`, `privacy`, `terms` or `footer` |
| `branding.content.{name}.body` | string or map | `(empty)` | No | One string for every language or a map from language code to string with an optional `default`; empty means built-in content only |

#### `seo.*`: SEO

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `seo.keywords` | array | `[]` | No | Meta keywords (list) |
| `seo.author` | string | `""` | No | Author/organization name |
| `seo.og_image` | string | `""` | No | OpenGraph image URL for social sharing |
| `seo.twitter_handle` | string | `""` | No | Twitter @handle for cards |
| `seo.title_separator` | string | `" - "` | No | Separator between the title and the tagline in <title> |
| `seo.meta_tags` | object | `{}` | No | Extra <meta name="..." content="..."> tags |
| `seo.canonical` | string | `""` | No | Absolute https URL that replaces the request origin in canonical and og:url links |
| `seo.noindex` | boolean | `false` | No | true = every page is marked noindex,nofollow (a private instance) |
| `seo.opengraph.enabled` | boolean | `true` | No | false = no og:* tags |
| `seo.opengraph.type` | string | `website` | No | og:type |
| `seo.opengraph.site_name` | string | `""` | No | og:site_name |
| `seo.twitter.enabled` | boolean | `true` | No | false = no twitter:* tags |
| `seo.twitter.card` | string | `summary_large_image` | No | summary or summary_large_image |
| `seo.twitter.creator` | string | `""` | No | @handle of the content creator |
| `seo.verification.google` | string | `""` | No | Google Search Console verification code |
| `seo.verification.bing` | string | `""` | No | Bing Webmaster Tools |
| `seo.verification.yandex` | string | `""` | No | Yandex Webmaster |
| `seo.verification.baidu` | string | `""` | No | Baidu Webmaster |
| `seo.verification.pinterest` | string | `""` | No | Pinterest verification |
| `seo.verification.facebook` | string | `""` | No | Facebook domain verification |
| `seo.verification.custom` | array | `[]` | No | Custom meta tags (see below) |
| `seo.sitemap.max_urls` | integer | `50000` | No | Sitemap protocol limit |
| `seo.sitemap.include_images` | boolean | `false` | No | Add <image:image> entries for each page's images (see "Sitemap images") |
| `seo.feed.max_items` | integer | `50` | No | Entries per feed |
| `seo.feed.title` | string | `""` | No | Channel/feed title |

#### `page.*`: Pages

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `page.contact.enabled` | boolean | `true` | No | Enable the report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha` | string | `simple` | No | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha_site_key` | string | `""` | No | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha_secret_key` | string | `""` | No | Captcha secret (secret) |
| `page.contact.success_message` | string | `"Thank you for your message. We'll respond soon."` | No | Success message after form submission |
| `page.help.content` | string | `""` | No | Help page content (markdown supported) Project-specific - must be defined per application |
| `page.help.mcp` | string | `""` | No | MCP help section (#project), appended after the base MCP help sections |

#### `i18n.*`: Languages

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `i18n.default_language` | string | `en` | No | Language used when no supported visitor preference is available, including an unsupported `Accept-Language` header |
| `i18n.available_languages` | array | `[ar, de, en, es, fr, it, ja, zh]` | No | Languages offered in the language picker; defaults to every embedded locale |

#### `debug.*`: Debug

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `debug.pprof` | boolean | `true` | No | Serve pprof under `/debug/pprof/` in debug mode |
| `debug.log_queries` | boolean | `true` | No | Log SQL queries in debug mode |
| `debug.log_cache` | boolean | `true` | No | Log cache operations in debug mode |
| `debug.log_bodies` | boolean | `false` | No | Log request and response bodies in debug mode |
| `debug.max_body_log_size` | string | `10KB` | No | Largest body logged |
| `debug.block_profile_rate` | integer | `1` | No | Block profile rate (0 = off) |
| `debug.mutex_profile_fraction` | integer | `1` | No | Mutex profile fraction (0 = off) |
| `debug.runtime_endpoints` | boolean | `true` | No | Serve runtime endpoints in debug mode |

These settings only take effect while the explicit debug flag is on. `debug.pprof` and `debug.runtime_endpoints` independently control their endpoint groups and take effect on the next configuration reload. Query and cache logging can be disabled without disabling other diagnostics. Body logging is off by default; when enabled, bodies and headers are sanitized, and bodies larger than `debug.max_body_log_size` are omitted. A profile rate of `0` disables that profile.

#### `healthz.*`: Health

| Key | Type | Default | Restart required | Description |
|-----|------|---------|------------------|-------------|
| `healthz.root.enabled` | boolean | `false` | No | Also mount `/healthz` on the same handler as `/server/healthz` |

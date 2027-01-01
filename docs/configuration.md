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

Override the detected config root with `--config`. On first run, the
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

`terminal.color` accepts `auto` or a truthy/falsey value and defaults to
automatic detection. `terminal.emoji` defaults to automatic detection and
accepts a truthy/falsey value. `VIDVEIL_OUTPUT_COLOR` and
`VIDVEIL_OUTPUT_EMOJI` supply the corresponding values at startup. Both
settings apply only when stdout is a capable terminal and `NO_COLOR` is unset
or empty. A non-empty `NO_COLOR` disables color and emoji regardless of flags,
configuration, or environment settings. `TERM=dumb` disables configured
color and all emoji; the CLI `--color=on` flag can restore ANSI color only.

Directory startup paths use a dedicated order: the matching flag, the matching
environment variable, the YAML `data.dir`, `cache.dir`, `logging.dir`, or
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
- `server.operator_token`: generate and save an operator token in `secrets.yml`.
- `security.encryption_key`: generate and save the at-rest encryption key in
  `secrets.yml`.
- `ssl.key`: use the key contained in the configured `ssl.cert` file.
- `server.base_path`: serve from the root path.
- `db.driver`: use SQLite.
- `db.url`: use SQLite at `{db_dir}/server.db`.
- `web.cors`: disable CORS headers.
- `web.headers.dns_prefetch_control`: omit the header and use the browser
  default.
- `web.security_txt.policy`: show the built-in safe-harbor text.
- `logging.level`: use the level selected by application mode.
- `logging.syslog.address`: disable remote syslog.
- `logging.audit_log.group`: do not grant a group access to the audit log.
- `metric.loki.url`: disable Loki forwarding.
- `metric.loki.status_token`, `metric.prometheus.token`,
  `metric.grafana.token`: generate and save their token in `secrets.yml`
  when unset.
- `ssl.letsencrypt.email`: use `contact.admin.email`.
- `contact.general.email`: publish no general contact address.
- `notify.email.from.name`: use the application title.
- `notify.email.from.address`: use `no-reply@{fqdn}`.
- `notify.email.reply_to`: omit the Reply-To header.
- `notify.email.smtp.host`: autodetect a local mail server.
- `update.min_version.cli`: do not enforce a minimum CLI version.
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
terminal:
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
      max_age: 43200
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
  cookie_expiry: 1y
  idle_retention: 0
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
lifetime, and optional idle-owner purge. When `idle_retention` is greater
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
`geoip.unknown` controls requests whose successful lookup has no
country, independently of the country allowlist. `geoip.tor` applies
only when the request Host matches the active Tor hidden-service address; it
does not classify clearnet traffic from a Tor exit node.

```yaml
data:
  security_dir: "{data_dir}/security"
  nvd:
    url: https://nvd.nist.gov/feeds/json/cve/2.0
  trivy:
    enabled: false
    url: ghcr.io/aquasecurity/trivy-db:2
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

Set `update.min_version.cli` to require a minimum companion CLI version.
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
accepts the configured `server.operator_token` only as `Authorization: Bearer {token}`.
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
for each sink with `metric.loki.debug` or `logging.syslog.debug`. It only forwards debug events while
the application logger is producing them; application mode does not enable
forwarding by itself.

For Loki, set a full `metric.loki.url` ending in
`/loki/api/v1/push`. The sink sends JSON batches with nanosecond timestamps.
Labels must remain low-cardinality; request IDs, user IDs, IP addresses, and
paths are never labels. Optional tenant identity is sent in `X-Scope-OrgID`.
Choose `none`, `bearer`, or `basic` authentication. The bearer token, username,
and password are secrets stored only in `secrets.yml`, not in the URL. HTTPS is
recommended; HTTP is suitable only on a trusted network.

For remote syslog, configure `logging.syslog.address` and choose `udp`, `tcp`, or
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
  opengraph:
    image: https://assets.example.org/social-card.jpg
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
The onion address is private by default. Set `tor.publish_address: true` to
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
set `i2p.publish_address: true` to publish it in autodiscovery and health/help
surfaces. Tunnel lengths, quantities, signature type, bootstrap timeout, and
virtual port use the fixed values defined by the application and are not
configurable.

```yaml
i2p:
  # This example explicitly disables I2P; omit this key to use the
  # container-aware default (on in app containers, off elsewhere).
  enabled: false
  publish_address: false
  binary: ""
  sam_address: ""
```

Optional analytics is disabled when `analytics.provider` is empty or `none`.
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
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_TLS` | `notify.email.smtp.host`, `notify.email.smtp.port`, `notify.email.smtp.user`, and `notify.email.smtp.tls.mode`. An unset `SMTP_HOST` leaves autodetection enabled. |
| `SMTP_PASSWORD` | `notify.email.smtp.password` in `secrets.yml`. |
| `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL` | Sender name and address. |

`DATABASE_URL` takes precedence over every `DB_*` variable; `CACHE_URL` takes
precedence over every `CACHE_*` variable. When a full URL is set alongside
separate values, those values are ignored with one warning naming the variables.
The URL scheme selects the database driver or cache type. `DB_TYPE` selects a
driver when separate database settings are used.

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

## Reset cutoff

There are no configuration migrations. With `app_reset: true` in this
project's `SPEC.md`, an installation with a missing or old recorded template
version is reset at startup. The database is reset before files are wiped. The operator configures the application again. The current
reset cutoff is `202701010808`. The reset preserves database connection
settings, `{config_dir}/ssl/`, `tor/` and `i2p/` directories under config and
data, and the audit log. It deletes other contents in app-owned config, data,
database, cache, log and backup directories, including backups. It does not
follow symbolic links. The reset is destructive and there is no backup to
restore afterwards.

## Reference

### Configuration Key Reference

**This is the one place that defines a configuration key.** Every key of `server.yml` is listed once below with its default and meaning; every other part of this spec points here and never redefines a default. A key not in these tables is unknown and is removed from its file ("Unknown Keys"). A default here and a default in a YAML example elsewhere must be equal; when they differ, this table wins.

- Every key has a name and one sentence that says what changing it changes. A value that cannot be described that way is not a key.
- A key of a PROJECT-SPECIFIC feature (a raw-service port, a limit on the project's own content) is not in these tables: the project lists it in IDEA.md `## Business logic` under a section named for the feature, with its default and meaning, and it follows the rules of this list.
- A key is `{section}.{subject}.{property}`, at most four levels. The only exceptions are `logging.protocol.{service_id}.{log_id}.*`, `notify.email.smtp.tls.mode`, and the names inside a map value (the provider credential names under `ssl.letsencrypt.dns.credentials`), which are map entries, not keys. One word per idea: `enabled`, `expiry` (how long something issued stays valid), `retention` (how long or how many are kept), `timeout`, `schedule`, `file`, `dir`, `url`, `host`, `port`, `user`, `password`, `token`, `default_x`, `max_x`, `min_x`, `allow_x`, `require_x`. Lists are plural. No unit in a name.
- Secrets (`*.password`, `*.token`, `*_token`, `*.api_key`, `*secret_key`, `security.encryption_key`, `ssl.letsencrypt.dns.credentials`) belong in `secrets.yml`, which uses the same key paths. The one entry of `ssl.letsencrypt.dns.credentials` that is not a secret is the key file path `DNSUPDATE_TSIG_FILE`: a path is no credential, so it stays in `server.yml` or a drop-in ("Secrets File").
- Client keys are defined in "Client Configuration Key Reference" (`cli.yml`, PART 32), never in these tables.
- Reload: every key is live-reloadable except the restart-required settings of "Smart Config Reload" (`server.port`, `server.address`, `server.mode`, `server.daemonize`, `server.pid_file`, the TLS listener keys `ssl.enabled`, `ssl.cert`, `ssl.key` and `ssl.min_version`, a directory key, the database connection, `logging.audit_log.group` and `logging.audit_log.file`), which apply at the next start. `ssl.letsencrypt.*` reloads live.

#### `server.*`: Server identity

| Key | Default | Description |
|-----|---------|-------------|
| `server.port` | `{random}` | Port the server listens on: one port, or `{http},{https}`; empty picks a free 64xxx port once and saves it; `0:{https}` or `none:{https}` serves HTTPS only |
| `server.address` | `"[::]"` | IP address the server listens on; quote it, a bare `[::]` is a YAML list |
| `server.mode` | `production` | `production`, `development` or `debug`; sets log detail and debugging behavior (PART 6) |
| `server.api_version` | `v1` | Version segment of `/api/{api_version}/` routes; clients use the same |
| `server.base_path` | `/` | Path the application is served under behind a proxy; empty or `/` is the root. `/robots.txt` and `/.well-known/**` are also answered at the origin root |
| `server.operator_token` | (generated) | Secret that grants full operator access; generated at first run when empty, kept in `secrets.yml` |
| `server.pid_file` | `true` | Write a PID file at start; ignored in containers and on Windows |
| `server.daemonize` | `false` | Detach from the terminal when started by hand |

#### `data.*`, `cache.*`, `backup.dir`, `logging.dir`: Directories and data sources

| Key | Default | Description |
|-----|---------|-------------|
| `data.dir` | `{data_dir}` | Where application data is stored (`--data`, then `DATA_DIR`, then this key) |
| `cache.dir` | `{cache_dir}` | Where disposable files are cached on disk (`--cache`, then `CACHE_DIR`, then this key) |
| `data.nvd.url` | `"https://nvd.nist.gov/feeds/json/cve/2.0"` | Where the CVE database is downloaded from (a mirror for offline sites) |
| `data.trivy.enabled` | `false` | Also download the Trivy vulnerability database |
| `data.trivy.url` | `"ghcr.io/aquasecurity/trivy-db:2"` | Where the Trivy database is pulled from (OCI layer, schema version 2) |

The configuration directory has no key: `--config`, then `CONFIG_DIR`, then the platform default locate the file itself.

#### `db.*`: Database

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `db.driver` | `sqlite` | | Database type: `sqlite`, `libsql`, `postgres`, `mysql` (`mariadb`) or `mssql`; empty keeps SQLite |
| `db.url` | `""` | | Full connection string; when set it wins over the separate fields; empty uses SQLite at `{db_dir}/server.db`; `${DATABASE_URL}` ties it to the environment |
| `db.host` | `localhost` | | Database server host |
| `db.port` | `""` | | Database server port; empty uses the driver default (PostgreSQL `5432`, MySQL and MariaDB `3306`, SQL Server `1433`) |
| `db.name` | `{project_name}` | | Database name |
| `db.user` | `{project_name}` | | Database user |
| `db.password` | `""` | | Database password (secret); `${DB_PASSWORD}` ties it to the environment |
| `db.token` | `""` | | libSQL auth token (secret) |
| `db.tls.mode` | `""` | | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; empty follows the connection string ("TLS") |
| `db.tls.ca` | `""` | | CA file to trust for the database server (not used by `libsql`) |
| `db.tls.cert` | `""` | | Client certificate file for mutual TLS (not used by `libsql`) |
| `db.tls.key` | `""` | | Key file of that client certificate (not used by `libsql`) |
| `db.pool.max_open` | `25` | | Most connections open at once |
| `db.pool.max_idle` | `5` | | Most connections kept open while idle |
| `db.pool.max_lifetime` | `5m` | minutes | A connection older than this is replaced |
| `db.pool.max_idle_time` | `1m` | minutes | A connection idle longer than this is closed |

#### `db.cache.*`: Cache server (Valkey/Redis)

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `db.cache.type` | `memory` | | `memory`, `valkey`, `redis` or `none`; cluster and mixed mode need `valkey` or `redis` |
| `db.cache.url` | `""` | | Full connection string; when set it wins over the separate fields |
| `db.cache.host` | `localhost` | | Cache server host |
| `db.cache.port` | `6379` | | Cache server port |
| `db.cache.user` | `""` | | Cache ACL user |
| `db.cache.password` | `""` | | Cache password (secret) |
| `db.cache.db` | `0` | | Numbered database on the cache server |
| `db.cache.tls.mode` | `""` | | `off`, `require`, `verify-ca` or `verify-full`; empty follows the URL scheme (`rediss://`, `valkeys://` mean TLS) |
| `db.cache.tls.ca` | `""` | | CA file to trust for the cache server |
| `db.cache.tls.cert` | `""` | | Client certificate file for the cache |
| `db.cache.tls.key` | `""` | | Key file of that client certificate |
| `db.cache.pool_size` | `10` | | Most connections to the cache server |
| `db.cache.timeout` | `5s` | seconds | A cache operation is given up after this long |
| `db.cache.key_prefix` | `"{project_name}:"` | | Text put before every key, so applications can share one cache server |

#### `logging.*`: Log files and syslog

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `logging.dir` | `{log_dir}` | | Folder of the live log files (`--log`, then `LOG_DIR`, then this key) |
| `logging.level` | `""` | | `debug`, `info`, `warn` or `error`; empty follows `server.mode`; `debug` log output needs the debug flag or mode |
| `logging.rotate` | `weekly,50MB` | megabytes | When live logs roll over: `never`, `daily`, `weekly`, `monthly`, `yearly`, a size, or a time and a size joined by a comma ("Rotation Options") |
| `logging.retention` | `0` | files | Rotated files kept: a bare number is a count (`1` keeps one, `0` keeps none), a value with a unit (`30d`, `4w`, `6mo`) keeps by age, `forever` never deletes ("Retention Options") |
| `logging.compress` | `true` | | Gzip rotated files; live files are never compressed |
| `logging.access_log.file` | `access.log` | | Access log file name or path; a relative value is inside `logging.dir` |
| `logging.access_log.format` | `apache` | | `apache` (Combined), `apache_common`, `nginx`, `json` or `custom` |
| `logging.access_log.pattern` | `""` | | Line pattern used when the format is `custom`; empty falls back to `apache` with ONE warning |
| `logging.access_log.rotate` | `monthly` | megabytes | Rotation rule of the access log only |
| `logging.server_log.file` | `server.log` | | Server log file name or path |
| `logging.error_log.file` | `error.log` | | Error log file name or path |
| `logging.debug_log.file` | `debug.log` | | Debug log file name or path; written only in debug mode |
| `logging.security_log.file` | `security.log` | | Security log file name or path |
| `logging.security_log.format` | `fail2ban` | | `fail2ban`, `syslog`, `cef`, `json` or `text`; the generated Fail2ban rules need `fail2ban` |
| `logging.audit_log.file` | `audit.log` | | Audit log file name inside `logging.dir`: 1–64 characters of `[A-Za-z0-9._-]`, not ending in `.anchor` and not the name of another log |
| `logging.audit_log.format` | `ocsf` | | `ocsf` (OCSF events, one JSON object per line) or `cef` (for older tools) ("Audit Log Format") |
| `logging.audit_log.rotate` | `daily` | megabytes | Rotation rule of the audit log only |
| `logging.audit_log.retention` | `0` | files | As `logging.retention`, for rotated audit files; a compliance limit sets a minimum age ("Compliance Limits") |
| `logging.audit_log.group` | `""` | | System installs: an existing OS group that may read the audit log |
| `logging.audit_log.include_user_agent` | `true` | | Record the client's user agent with each audit entry that comes from a request |
| `logging.syslog.address` | `""` | | Syslog server `host`, `host:port` (`[::1]:514`) or an absolute Unix socket path; setting it turns syslog on |
| `logging.syslog.transport` | `udp` | | `udp`, `tcp` or `tls`; a missing port takes UDP and TCP 514, TLS 6514 |
| `logging.syslog.facility` | `user` | | Syslog facility |
| `logging.syslog.debug` | `false` | | Also send debug lines to syslog, only while debug mode produces them |
| `logging.syslog.tls.verify` | `true` | | Check the syslog server certificate |
| `logging.syslog.tls.ca` | `""` | | CA file to trust for the syslog server |
| `logging.syslog.tls.cert` | `""` | | Client certificate file for syslog |
| `logging.syslog.tls.key` | `""` | | Key file of that certificate |

Audit logging is required and has no switch. **Where rotated files go:** every rotated log moves to `{log_dir}/old/`, and every rotated audit log to `{log_dir}/audit/`; the live files stay in `{log_dir}`, a log with its own path included. The server creates both folders when missing.

#### `terminal.*`: Terminal output

| Key | Default | Description |
|-----|---------|-------------|
| `terminal.color` | `auto` | Color in the server's console output: `auto`, or a truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` wins |
| `terminal.emoji` | unset | Emoji in console output; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` wins |

#### `metric.*`: Metrics and network log sinks

| Key | Default | Description |
|-----|---------|-------------|
| `metric.enabled` | `true` | Serve the `/server/metrics` endpoint |
| `metric.root_alias` | `true` | Also serve it at `/metrics` |
| `metric.allow_unauthenticated` | `false` | Serve metrics without a token; firewalled networks only |
| `metric.prometheus.token` | `""` | Token Prometheus must send to scrape; generated into `secrets.yml` when unset |
| `metric.grafana.token` | `""` | Token Grafana must send to scrape; generated into `secrets.yml` when unset |
| `metric.loki.url` | `""` | Loki push URL, which MUST end in `/loki/api/v1/push` ("Loki sink"); setting it turns Loki forwarding on |
| `metric.loki.user` | `""` | User name for Loki Basic authentication |
| `metric.loki.password` | `""` | Password for Loki Basic authentication (secret) |
| `metric.loki.push_token` | `""` | Bearer token sent to Loki (secret); when set it is used instead of user and password |
| `metric.loki.status_token` | `""` | Token a caller needs to read the Loki delivery status; generated into `secrets.yml` when unset |
| `metric.loki.tenant` | `""` | Loki tenant ID (`X-Scope-OrgID`) |
| `metric.loki.environment` | `""` | Value of the `environment` label on every line |
| `metric.loki.debug` | `false` | Also send debug lines to Loki, only while debug mode produces them |

#### `ssl.*`: TLS

| Key | Default | Description |
|-----|---------|-------------|
| `ssl.enabled` | `auto` | Serve HTTPS: `auto` turns it on when a valid certificate matching `{fqdn}` is found ("Certificate Lookup Order") or Let's Encrypt is on; `true` forces it, `false` keeps plain HTTP (set `false` behind a reverse proxy that speaks HTTP to this server) |
| `ssl.cert` | `""` | Your certificate file (PEM, full chain), used instead of the automatic search; user managed, never renewed by the server |
| `ssl.key` | `""` | Key file of that certificate; empty means the key is in the `ssl.cert` file |
| `ssl.min_version` | `"TLS1.2"` | Oldest TLS version accepted: `TLS1.2` or `TLS1.3` |
| `ssl.letsencrypt.enabled` | `false` | Get and renew a certificate from Let's Encrypt |
| `ssl.letsencrypt.email` | `""` | Contact address given to Let's Encrypt; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | `http-01` | How ownership is proven: `http-01`, `tls-alpn-01` or `dns-01` |
| `ssl.letsencrypt.domains` | `[]` | Extra names for the certificate, added to the `DOMAIN` hosts without duplicates |
| `ssl.letsencrypt.staging` | `false` | Use the Let's Encrypt test server; its certificates are not trusted |
| `ssl.letsencrypt.dns.provider` | `""` | DNS service used for `dns-01` |
| `ssl.letsencrypt.dns.credentials` | `{}` | That service's lego environment variables and values (secrets), for example `DNSUPDATE_TSIG_KEY: "acme"` |

#### `limit.*`: Limits

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `limit.rate.read.requests` | `120` | | Page and API reads one client may make per minute |
| `limit.rate.write.requests` | `10` | | Changes one client may make per minute |
| `limit.rate.health.requests` | `120` | | Health checks one client may make per minute |
| `limit.rate.token_ops.requests` | `10` | | Token create, reveal, rotate and revoke attempts per 15 minutes |
| `limit.rate.auth_failures.per_ip` | `5` | | Failed logins from one IP before it is locked for 15 minutes |
| `limit.rate.per_client_max` | `240` | | Most requests of all kinds one client may make per minute |
| `limit.max_body_size` | `10MB` | megabytes | Largest body of an ordinary request; uploads have their own limit |
| `limit.max_active_requests` | unset | | Requests handled at once before answering `503`; unset is `max(32, min(4096, logical CPUs × 64))` |
| `limit.timeout.read` | `30s` | seconds | Longest time to receive an ordinary request |
| `limit.timeout.write` | `30s` | seconds | Longest time to send an ordinary response |

A request "client" is the token when the request carries a valid one, otherwise the IP address.

#### `compression.*`, `web.*`: Web

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `compression.level` | `5` | | Compression effort 1-9 (gzip, brotli); `0` turns compression off |
| `web.cors` | `"*"` | | Which other sites may call this server: `*` (every origin, no credentials), `fqdn`, `remote`, a list of origins or a mix; empty means none ("CORS") |
| `web.hsts.max_age` | `2y` | seconds | How long browsers must use HTTPS only; `0` turns HSTS off; under one year the site cannot be preloaded |
| `web.hsts.include_subdomains` | `true` | | Apply that rule to subdomains too |
| `web.hsts.preload` | `true` | | Ask browsers to ship the domain as HTTPS-only; hard to undo, and needs `include_subdomains` and at least one year |
| `web.csp.mode` | `enforce` | | Content Security Policy: `enforce`, `report-only` or `off` |
| `web.headers.honor_gpc` | `true` | | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | `false` | | Treat `DNT: 1` like that signal, except for the sale opt-out |
| `web.robots.allow` | `["/", "/api"]` | | Paths search engines may crawl |
| `web.robots.deny` | `[]` | | Paths they may not; these also leave the sitemap |
| `web.security_txt.report_url` | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | | First place to report a vulnerability |
| `web.security_txt.policy` | `""` | | Your disclosure policy page (Markdown, at most 65,536 bytes); empty uses the built-in safe-harbor text |
| `web.security_txt.keyservers` | `["keys.openpgp.org"]` | | Where the security PGP key is published; `[]` publishes nowhere |

The `Expires` line of `security.txt` is calculated at generation, one year ahead; it has no key.

#### `branding.*`, `announcements.*`: Branding

| Key | Default | Description |
|-----|---------|-------------|
| `branding.title` | `{app_name}` | Name shown everywhere (brand, page titles, About, e-mail); default is the IDEA.md project variable `app_name`, or `project_name` without one |
| `branding.tagline` | `""` | Short slogan: one string, or a map of language tag to string |
| `branding.description` | `""` | Longer text used in page metadata (meta, OpenGraph, manifest, `llms.txt`, health); it never replaces the About content, which comes from IDEA.md |
| `branding.favicon` | `""` | Browser tab icon: an `https://` URL, a `data:` URI or a file name in `{data_dir}/assets/` |
| `branding.logo` | `""` | Logo, in the same three forms |
| `branding.theme` | `dark` | Theme for visitors without a theme cookie: `dark`, `light` or `auto` |
| `branding.accent` | `""` | Brand color `#RRGGBB`; empty uses the built-in one |
| `branding.content.{name}.format` | `md` | `md`, `html` or `txt` for your text; `header` and `footer` are `html` only; `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | (empty) | Your text: one string, or a map from language code to string with an optional `default`; empty leaves the built-in content |
| `announcements.messages` | `[]` | Banners shown to visitors; none listed means no banner |

#### `security.*`: Security

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `security.blocklists.enabled` | `true` | | Block addresses on threat lists |
| `security.blocklists.sources` | `[]` | | Lists added to the built-in `firehol_level1`, which is always active |
| `security.blocklists.message` | `""` | | Text a blocked visitor sees; empty uses the translated access denied message |
| `security.ip_block.addresses` | `[]` | | IPs and CIDR ranges that are always blocked |
| `security.allowlist` | `[]` | | IPs and CIDR ranges that skip blocklists, country rules and rate limits; entries are `cidr` with an optional `description`, or a bare string ("Allowlist", PART 12) |
| `security.encryption_key` | `""` | | Key that encrypts stored secrets (base64, 32 bytes); generated at first run, never edited by hand (secret) |
| `security.reports.retention` | `365d` | days | How long closed security reports are kept |

#### `restore.*`, `proxy.*`: Restore and proxy

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `restore.max_archive_size` | `20GB` | megabytes | Largest backup file that can be restored |
| `restore.max_expanded_size` | `50GB` | megabytes | Largest size a backup may unpack to |
| `proxy.trusted` | `[]` | | Extra proxy addresses whose forwarded headers are believed (the always-trusted ranges are never listed) |
| `proxy.ip_header` | `auto` | | Header carrying the visitor's IP; `auto` tries the common ones ("Client IP Detection") |

#### `token.*`: Tokens

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `token.cookie_expiry` | `1y` | days | How long the owner cookie lasts; each use restarts it |
| `token.idle_retention` | `0` | days | Delete an owner with no resources after this long without use; `0` never |
| `token.max_linked` | `25` | | Most active linked tokens per owner |

#### `notify.*`, `contact.*`: Notifications and contacts

| Key | Default | Description |
|-----|---------|-------------|
| `notify.email.smtp.host` | `""` | Mail server; empty looks for a local one |
| `notify.email.smtp.port` | `587` | Mail server port |
| `notify.email.smtp.user` | `""` | Mail account |
| `notify.email.smtp.password` | `""` | Mail password (secret) |
| `notify.email.smtp.tls.mode` | `auto` | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from.name` | `""` | Sender name; empty uses the title |
| `notify.email.from.address` | `""` | Sender address; empty is `no-reply@{fqdn}` |
| `notify.email.reply_to` | `""` | Reply-To address of outgoing e-mail; empty sends none |
| `notify.email.events` | `[backup_failed, ssl_expiring, ssl_renewal_failed, security_alert, scheduler_error, update_installed, update_failed, update_staged, maintenance_entered, maintenance_recovered]` | Events e-mailed to the operator; also listable: `startup`, `shutdown`, `backup_complete`, `ssl_renewed`, `update_available`, `ip_blocked` (an IP block other than the abuse-detection block, which always e-mails). Required Security events are always sent and are not listed; `security_alert` (the other security notices) is not one of them |
| `notify.disk_low.threshold` | `85` | Warn when the disk is this percent full; `0` turns the warning off |
| `contact.admin.email` | `"webmaster@{fqdn}"` | Where server alerts go; never shown publicly; empty is the same as unset |
| `contact.security.email` | `"security@{fqdn}"` | Public address for vulnerability reports |
| `contact.abuse.email` | `"abuse@{fqdn}"` | Public address for abuse reports; `""` falls back to general, then admin |
| `contact.general.email` | `""` | Public general address; empty shows none, and mail for this role goes to the admin address |
| `contact.postmaster.email` | `"postmaster@{fqdn}"` | Where mail-system problems go, never public; `""` falls back to the admin address |
| `contact.dpo.name` | `""` | Data protection officer's name |
| `contact.dpo.email` | `""` | Data protection officer's address |
| `contact.{role}.webhooks.{transport}` | `""` | Chat or web address that also receives that role's messages; `{transport}` is `telegram`, `discord`, `slack`, `generic` or one IDEA.md declares, with its signing secret in the sibling `{transport}_secret`; `{role}` is `admin`, `security`, `abuse` or `general` |

#### `scheduler.*`: Scheduler

Only tasks an operator may turn off have `enabled`; every other task always runs on its fixed schedule ("Built-in Tasks").

| Key | Default | Description |
|-----|---------|-------------|
| `scheduler.timezone` | `America/New_York` | Time zone task times are written in |
| `scheduler.geoip_update.enabled` | `true` | Keep the country database up to date |
| `scheduler.geoip_update.schedule` | random minute on Sunday from 03:00 to 05:59 | When (cron or `@every {duration}`); saved at first run |
| `scheduler.blocklist_update.enabled` | `true` | Keep threat lists up to date |
| `scheduler.blocklist_update.schedule` | random minute from 03:00 to 05:59 | When |
| `scheduler.cve_update.enabled` | `true` | Keep the vulnerability database up to date |
| `scheduler.cve_update.schedule` | random minute from 03:00 to 05:59 | When |
| `scheduler.update_check.enabled` | `true` | Check for new releases |
| `scheduler.update_check.schedule` | random minute from 03:00 to 05:59 | When |
| `scheduler.public_ip_refresh.enabled` | `true` | Look up the server's public IP address for links |
| `scheduler.backup_daily.enabled` | `true` | Make a daily backup |
| `scheduler.backup_daily.schedule` | `"0 2 * * *"` | When |
| `scheduler.backup_hourly.enabled` | `false` | Also make hourly incremental backups |
| `scheduler.backup_hourly.schedule` | `"@hourly"` | When |

#### `builds.*`: Builds (only a feature that builds user-supplied source)

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `builds.egress_proxy` | `""` | | Upstream proxy URL, the build's only route out; empty gives the build no network |
| `builds.egress_proxy_token` | `""` | | Bearer token that proxy requires (secret) |

#### `backup.*`, `update.*`, `cli.*`: Backups, updates, CLI

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `backup.dir` | `{backup_dir}` | | Where backups are written (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.retention.daily` | `1` | copies | Daily full backups kept (1-365) |
| `backup.retention.weekly` | `0` | copies | Weekly backups kept (0-52) |
| `backup.retention.monthly` | `0` | copies | Monthly backups kept (0-12) |
| `backup.retention.yearly` | `0` | copies | Yearly backups kept (0-10) |
| `backup.retention.max_size` | `"10%"` | megabytes | Most space all backups may use: a percent with `%`, or a size; `0` is unlimited |
| `backup.encryption.password` | `""` | | Setting it encrypts backups (secret) |
| `update.branch` | `stable` | | Release channel: `stable`, `beta` or `devel` |
| `update.auto_install` | `false` | | Install updates instead of only announcing them; needs the update check |
| `update.defer` | `0` | days | Wait this long after a release before installing it |
| `update.min_version.cli` | `""` | | Oldest CLI accepted; empty accepts any |
| `cli.binary_download.require_auth` | `false` | | A token is needed to download the CLI |

#### `tor.*`, `i2p.*`, `geoip.*`: Overlay networks and countries

| Key | Default | Description |
|-----|---------|-------------|
| `tor.enabled` | `true` | Run a `.onion` service when the `tor` binary is found |
| `tor.binary` | `""` | Path to the `tor` binary; empty finds it |
| `tor.contact_email` | `""` | The only address shown to Tor visitors |
| `tor.publish_address` | `false` | Show the `.onion` address on public pages and discovery |
| `tor.outbound` | `false` | Send this server's outgoing requests through Tor |
| `i2p.enabled` | `false` | Run an I2P site; the default is `true` in an application container |
| `i2p.binary` | `""` | Path to `i2pd`; empty finds it |
| `i2p.sam_address` | `""` | External I2P router (`host:port`) used when `i2pd` is not installed |
| `i2p.publish_address` | `false` | Show the `.b32.i2p` address publicly |
| `geoip.deny_countries` | `[]` | Country codes to block |
| `geoip.allow_countries` | `[]` | Only these countries get in; overrides the deny list |
| `geoip.unknown` | `allow` | `allow` or `block` visitors with no known country |
| `geoip.tor` | `allow` | `allow` or `block` visitors on the `.onion` address |
| `geoip.content_restrictions` | `{}` | Content hidden per country code |
| `geoip.presets` | `{}` | Named country lists reused in allow and deny |

#### `privacy.*`, `compliance.*`: Privacy and compliance

| Key | Default | Description |
|-----|---------|-------------|
| `privacy.data.sold` | `false` | User data is sold; changes the notices and adds an opt-out |
| `privacy.data.stored_on_server` | `true` | The privacy page says data stays on this server |
| `privacy.data.sharing` | the three conditions of "Privacy & Consent" | Sharing conditions listed on the privacy page |
| `privacy.retention.period` | the retention text of "Privacy & Consent" | Privacy page text on how long data is kept; it deletes nothing |
| `privacy.consent.message` | the banner text of "Privacy & Consent" | Cookie banner text |
| `privacy.consent.message_sold` | the sale banner text of "Privacy & Consent" | Banner text used when data is sold |
| `privacy.consent.policy_url` | `"/server/privacy"` | Where the banner's privacy link goes |
| `privacy.consent.policy_version` | `"1"` | Recorded with each consent; raise it when the policy changes |
| `privacy.cookies.preferences_enabled` | `true` | Offer the preference cookie choice |
| `privacy.cookies.analytics_enabled` | `true` | Offer the analytics cookie choice |
| `privacy.third_party.services` | `[]` | Outside services listed on the privacy page; enabled ones are added automatically |
| `compliance.standards` | `[]` | Standards to enforce: `gdpr`, `ccpa`, `hipaa`, `soc2`, `pci_dss`, `iso27001`, `fedramp`, `lgpd`, `pipeda`, `appi`, `pdpa_th`, `pdpa_sg`; each one's effects are in "Compliance Limits" and "Compliance-Specific Behaviors"; an empty list written here is a real value (every standard off) and overrides lower layers |

An option of one standard, such as a GDPR region allow-list, is not a template key: a project that needs one declares it in IDEA.md `## Business logic`.

#### `analytics.*`, `maps.*`: Outside services

| Key | Default | Description |
|-----|---------|-------------|
| `analytics.provider` | `""` | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare`; empty or `none` is off |
| `analytics.id` | `""` | Your site ID at that service |
| `analytics.url` | `""` | Address of a self-hosted analytics server (required for matomo, piwik, owa, umami) |
| `maps.provider` | `openstreetmap` | `openstreetmap`, `custom` or `off`; maps exist only when IDEA.md declares one |
| `maps.tile_url` | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | Where map images come from |
| `maps.attribution` | `"© OpenStreetMap contributors"` | Credit line shown on the map |
| `maps.proxy` | `false` | The server fetches map images, so no visitor contacts the provider (required for Tor and I2P visitors) |
| `maps.geocoder_url` | `"https://nominatim.openstreetmap.org"` | Service that turns addresses into coordinates |

#### `seo.*`: Search and link previews

| Key | Default | Description |
|-----|---------|-------------|
| `seo.keywords` | `[]` | Page keywords |
| `seo.author` | `""` | Author name in page metadata |
| `seo.title_separator` | `" - "` | Text between title and tagline in `<title>` |
| `seo.meta_tags` | `{}` | Your own extra meta tags |
| `seo.canonical_url` | `""` | Preferred address search engines should index; empty uses the request origin |
| `seo.noindex` | `false` | Ask search engines not to index; the sitemap and feeds are still served |
| `seo.opengraph.enabled` | `true` | Send OpenGraph link-preview tags |
| `seo.opengraph.image` | `""` | Preview image |
| `seo.opengraph.site_name` | `""` | Preview site name; empty uses the title |
| `seo.twitter.enabled` | `true` | Send Twitter card tags |
| `seo.twitter.card` | `summary_large_image` | `summary` or `summary_large_image` |
| `seo.twitter.site` | `""` | Your site's @handle |
| `seo.twitter.creator` | `""` | The content author's @handle |
| `seo.verification.google`, `.bing`, `.yandex`, `.baidu`, `.pinterest`, `.facebook` | `""` | Ownership code that service gave you |
| `seo.verification.custom` | `[]` | Other verification tags |
| `seo.feed.title` | `""` | Feed name; empty uses the title |

#### `page.*`, `i18n.*`, `domains.*`, `healthz.*`: Pages, languages, domains, health

| Key | Default | Bare number | Description |
|-----|---------|-------------|-------------|
| `page.contact.enabled` | `true` | | Show the public report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha.provider` | `simple` | | `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha.site_key` | `""` | | Public key from the captcha service |
| `page.contact.captcha.secret_key` | `""` | | Secret key from the captcha service (secret) |
| `page.contact.success_message` | `"Thank you for your message. We'll respond soon."` | | Message after the form is sent |
| `page.help.content` | `""` | | Help page text (Markdown) |
| `i18n.default_language` | `en` | | Language when the visitor has no preference |
| `i18n.available_languages` | `[ar, de, en, es, fr, it, ja, zh]` | | Languages offered; the six required ones cannot be removed, and every extra locale the project embeds is added |
| `domains.enabled` | `true` | | Accept any name whose DNS points at the server ("Custom Domains (DNS Only)") |
| `domains.max` | `50` | | Most accepted names at once; `0` is unlimited |
| `healthz.root_alias` | `false` | | Also answer health checks at `/healthz` |

#### Recorded state (written by the server, not settings)

The server writes these beside the settings. They are never edited by hand, never in the admin panel as settings, and never removed as unknown keys.

| Key | File | What it records |
|-----|------|-----------------|
| `server.spec_version` | `server.yml` and `server.db` | The `%Y%m%d%H%M` of this specification the install was set up with ("No Migrations") |
| `security.encryption_key_version` | `secrets.yml` | Version of the at-rest key, raised by each rotation |

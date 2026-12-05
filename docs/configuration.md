# Configuration

Vidveil uses `server.yml` for runtime configuration. Optional `yaml.d/*.yml`
and `yaml.d/*.yaml` files beside it split larger configurations into
byte-wise filename order. Maps merge recursively; later scalar and list values
replace earlier values. Only environment variables explicitly documented by the
AI.md startup contract are read; environment variables do not provide generic
config-key overrides. First-run initialization variables are saved to config and
ignored on later starts. The server watches both the main file and the drop-in
directory, and backs up the directory when present. Secret-bearing files must use mode `0600`; writable
drop-ins are refused.

## Config File Locations

| Platform | Path |
|---|---|
| Linux (root) | `/etc/apimgr/vidveil/server.yml` |
| Linux (user) | `~/.config/apimgr/vidveil/server.yml` |
| macOS (user) | `~/Library/Application Support/apimgr/vidveil/server.yml` |
| Windows | `%AppData%\apimgr\vidveil\server.yml` |
| Docker | `/config/vidveil/server.yml` |

Override the detected config root with `--config`.

## MCP and agent discovery

MCP and the generated `llms.txt` document are always available. MCP routes
use the existing Bearer authentication rules. The discovery document includes
endpoint metadata from OpenAPI and omits metrics and operator-only actions.

```yaml
output:
  color: false  # Optional; CLI --color takes precedence, then NO_COLOR and terminal detection
  emoji: true   # Optional; overrides NO_COLOR, but TERM=dumb always disables emoji output
server:
  branding:
    content:
      about: ""
      privacy: ""
      terms: ""
  pages:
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
  tokens:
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
`server.contact.general.email` and `server.contact.security.email` populate
the corresponding lines in the discovery file when set.
`web.reports.rate_limit_per_minute` and `web.reports.rate_limit_per_ip_burst`
set simultaneous per-IP weighted-window ceilings for browser Reporting API
requests across all report types. Their defaults are 60 per minute and 10 per
10 seconds; every request with a recognized route and supported report media
type counts against both limits.
`server.tokens` controls the active linked-token limit, sliding owner-cookie
lifetime, and optional idle-owner purge. When `idle_purge_days` is greater
than zero, the built-in daily scheduler removes tokens for owners with no
favorites and no token use during that period. Owners with favorites are
retained. The default value `0` disables purging.

Security data sources are configured in `yaml.d/security.yml`. NVD is
refreshed by the built-in scheduler; its API key is an optional secret and
belongs in `secrets.yml`. CPE filtering stays disabled until a verified
dependency-to-CPE mapping exists. Trivy database updates are optional and
disabled by default.

GeoIP is always active and updates its databases through the built-in
scheduler. `server.geoip.presets` stores empty-by-default, operator-authored
country-code lists. To reuse one, copy its codes into `deny_countries` or
`allow_countries`; presets never apply automatically. Content restrictions
must remain empty because VidVeil has no durable, public,
user-addressable content records; transient search results are not eligible.
Country restrictions remain empty by default, and unavailable GeoIP data
applies no restrictions.

```yaml
data:
  security_dir: "{data_dir}/security"
  cve:
    source: https://services.nvd.nist.gov/rest/json/cves/2.0
    filter_by_cpe: false
  trivy:
    enabled: false
    source: ghcr.io/aquasecurity/trivy-db:2
```

To use an NVD API key, set `data.cve.api_key` in `secrets.yml`. When Trivy
updates are enabled, the server pulls the configured OCI database artifact and
refreshes it according to its embedded `NextUpdate` metadata.
`server.pages.help.mcp` is VidVeil-specific Markdown appended to the base guide
at `/server/help/mcp`; it defaults to the project guidance above and can be
edited in `yaml.d/pages.yml`.
`server.pages.help.content` supplies the Markdown shown at `/server/help` and
returned by `GET /api/{api_version}/server/help`. Set one scalar for shared
content, or a language map; the server selects the exact request language,
then `default`, then the built-in help content.

```yaml
server:
  pages:
    help:
      content:
        default: "Search VidVeil with a phrase or a bang such as `!ph`."
        fr: "Recherchez dans VidVeil avec une phrase ou un raccourci comme `!ph`."
```

## Minimal Example

If `server.port` is omitted, Vidveil selects a random unused port in the `64xxx` range on first run and saves it to `server.yml`.

```yaml
server:
  address: "[::]"
  port: "64893"
  cors:
    allowed_origins:
      - "*"
    max_age: 86400
```

`server.cors.allowed_origins` accepts `"*"` (the default), one or more exact
HTTP(S) origins, or the single empty string (`[""]`) to disable CORS headers.
When the list is empty, origins from `DOMAIN` and trusted reverse-proxy origin
values are used; if none are available, the server falls back to `*`. Credentials are
enabled only for a specific origin, never with `*`. CORS preflight allows the
documented API methods and authentication headers, and defaults to a 24-hour
preflight cache.

Operator restores use compressed and expanded archive limits, plus entry-count
and path-length limits. Restore has no compression-ratio or per-file limit;
the configured expanded-size ceiling applies to the complete archive. The
defaults follow AI.md PART 21:

```yaml
server:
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

Set `server.update.cli_min_version` to require a minimum companion CLI version.
The value is returned by `/api/autodiscover`; an empty value disables the
minimum-version check.

The companion CLI updater checks `/api/autodiscover` and downloads platform
binaries from the server's local release directory. The operator or package
must provision the CLI binaries, `version.txt`, and `sha256.txt` in
`{data_dir}/cli/`; the server verifies each checksum before advertising or
serving a binary. By default downloads are public; private deployments can
require the configured operator token:

```yaml
# yaml.d/maintenance.yml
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
for each sink with `server.logs.remote.loki.forward_debug` or
`server.logs.remote.syslog.forward_debug`. It only forwards debug events while
the application logger is producing them; application mode does not enable
forwarding by itself.

For Loki, set `server.logs.remote.loki.enabled` and a full `push_url` ending in
`/loki/api/v1/push`. The sink sends JSON batches with nanosecond timestamps.
Labels must remain low-cardinality; request IDs, user IDs, IP addresses, and
paths are never labels. Optional tenant identity is sent in `X-Scope-OrgID`.
Choose `none`, `bearer`, or `basic` authentication. The bearer token, username,
and password are secrets stored only in `secrets.yml`, not in the URL. HTTPS is
recommended; HTTP is suitable only on a trusted network.

For remote syslog, configure `server.logs.remote.syslog.address` and choose
`udp`, `tcp`, or `tls`. Messages use RFC 5424. UDP defaults to port 514; TLS
defaults to 6514. Plain TCP defaults to port 514 when no port is supplied. Plain UDP and TCP
provide neither confidentiality nor peer authentication. TLS verifies the peer
by default, requires TLS 1.2 or newer, and may use a custom CA and mutual TLS
client certificate. Relative TLS file paths resolve from `{config_dir}/ssl/`;
the resolved files must remain inside `{config_dir}` and must be regular files,
not symlinks. The client private key must have mode `0600`. Backups include
only referenced syslog TLS files and restore them to their configured paths,
with the private key restored as `0600`. In cluster mode, provision these
files on each node; cluster join does not copy them.

Metrics routes provide Prometheus and Grafana services plus the read-only Loki
delivery status resource at `/server/metrics/loki`. Each metrics service has
its own bearer token by default, including Loki status.

## Branding and SEO Images

Branding images accept local file paths or remote HTTPS URLs. The server stores
generated variants in its data directory and refreshes configured sources on
startup and daily by default. Set `server.branding.refresh_interval` to a Go
duration such as `12h` to change the internal scheduler interval.

```yaml
server:
  branding:
    logo: /etc/apimgr/vidveil/logo.png
    favicon: https://assets.example.org/favicon.png
    refresh_interval: 24h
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
`server.seo.sitemap.max_urls` is limited to the sitemap protocol maximum of
50,000 URLs, and `include_images` adds the configured OpenGraph image (or the
embedded default icon) to each listed page. The sitemap is always served and
includes only pages allowed by `web.robots.allow` and not denied by
`web.robots.deny`.

`/feed.xml` (Atom 1.0) and `/rss.xml` (RSS 2.0) are always served. They list
recent search queries only after privacy filtering, retain at most
`server.seo.feed.max_items` entries in memory, and clear them on restart. Feeds
never include results, IP addresses, users, or sessions. Configure
`server.seo.feed.max_items` from 1 to 200 (default `50`) and optionally set
`server.seo.feed.title`; an empty title uses the configured branding title.

## Runtime Data Paths

- Docker config root: `/config/`
- Docker data root: `/data/`
- Docker logs: `/data/log/vidveil/server.log`
- Vidveil config file in Docker: `/config/vidveil/server.yml`
- Vidveil data root in Docker: `/data/vidveil/`

## Tor

Vidveil auto-enables the built-in Tor hidden service when a compatible `tor` binary is available. The server manages its own Tor data under the Vidveil data directory.
The onion address is private by default. Set `server.tor.expose: true` to
publish it in autodiscovery and health/help surfaces. Autodiscovery requests
received over Tor return an empty `urls` list and put the onion address only in
the dedicated `onion` field.

## I2P

The I2P eepsite is enabled by default in an application container and disabled
by default on bare-metal, VM, and system-container installs. An explicit
`server.i2p.enabled` or `--i2p` setting overrides that default. `I2P_ENABLED`
seeds `server.i2p.enabled` only when the server creates its configuration for
the first time; later starts use the saved setting. The `--i2p` flag applies
at every start and takes precedence over the saved value.
The server prefers a dedicated `i2pd` process and falls back to a reachable
SAM bridge. Its destination key is stored under the data directory and the
backend listener is loopback-only. The `.b32.i2p` address is private by default;
set `server.i2p.expose: true` to publish it in autodiscovery and health/help
surfaces.

```yaml
server:
  i2p:
    # This example explicitly disables I2P; omit this key to use the
    # container-aware default (on in app containers, off elsewhere).
    enabled: false
    expose: false
    binary: ""
    sam_address: "127.0.0.1:7656"
    virtual_port: 80
    inbound_length: 3
    outbound_length: 3
    inbound_quantity: 5
    outbound_quantity: 5
    signature_type: 7
    bootstrap_timeout: 300
```

Optional analytics is disabled when `server.tracking.type` is empty or `none`.
Supported types are `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`,
`umami`, `simple`, and `cloudflare`; provider-specific `id` and `url` formats
are validated at startup. Tracking runs only after visitor consent. Providers
that need configuration code use the same-origin `/server/tracking.js`
initializer; providers that do not need it load their external script alone.
Tracking is suppressed for Tor and I2P requests. The CSP adds the configured
provider origins without enabling inline scripts.

The public contact form is enabled by default and uses the built-in, single-use
arithmetic challenge. `server.pages.contact.captcha` may select `recaptcha` or
`hcaptcha` when both provider keys are configured. The provider secret remains
server-side; Tor, I2P, and text-browser requests always use the built-in
challenge.

## Environment Variables

| Variable | Description |
|---|---|
| `MODE` | Application mode |
| `CONFIG_DIR` | Override config root |
| `DATA_DIR` | Override data root |
| `LOG_DIR` | Override log root |
| `LISTEN` | Listen address; overrides `server.address` (default: `[::]`, dual-stack; `0.0.0.0` is IPv4-only) |
| `PORT` | Initial listen port (default: random `64xxx`, `80` in containers) |
| `CACHE_DIR` | Override cache directory (default: `/var/cache/apimgr/vidveil` when root, else `~/.cache/apimgr/vidveil`) |
| `BACKUP_DIR` | Override backup directory (default: `/mnt/Backups/apimgr/vidveil` when root, else `~/.local/share/Backups/apimgr/vidveil`) |
| `DATABASE_DIR` | Select the SQLite database directory (default: `<data-dir>/db`) |
| `SSL_DIR` | Override TLS certificate directory (default: `/etc/apimgr/vidveil/ssl` when root, else `~/.config/apimgr/vidveil/ssl`) |
| `SECURITY_DIR` | Override secret/key material directory (default: `/var/lib/apimgr/vidveil/security` when root, else `~/.local/share/apimgr/vidveil/security`) |
| `PID_FILE` | Override the pid file location (default: `/var/run/apimgr/vidveil.pid` when root, else `~/.local/share/apimgr/vidveil/vidveil.pid`) |
| `BASEURL` | Serve under a URL path prefix (e.g. `/app`); ignored when unset or `/` |
| `DOMAIN` | Force the server FQDN used to build absolute URLs (highest priority) |
| `HOSTNAME` | Operating-system or container-provided hostname, used only as the FQDN fallback after `os.Hostname()` when `DOMAIN` is unset; never stored |
| `TZ` | Time zone for scheduler timestamps (any IANA zone, e.g. `America/New_York`) |
| `APPLICATION_NAME` | First-run application title; saved to `yaml.d/branding.yml` and ignored after initialization |
| `APPLICATION_TAGLINE` | First-run application description; saved to `yaml.d/branding.yml` and ignored after initialization |
| `DB_TYPE` | First-run database driver (`sqlite` or `libsql`); `turso` and `sqlite3` are aliases |
| `DATABASE_DRIVER` | Deprecated first-run alias for `DB_TYPE` |
| `DB_HOST` | First-run SQLite file path or libSQL host; requires `DB_TYPE` unless it is an absolute path or `file:` URL |
| `DB_TOKEN` | First-run libSQL token; saved to `secrets.yml` |
| `DATABASE_URL` | First-run database connection URL; its scheme selects the driver and credentials are saved to `secrets.yml` |
| `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | Unsupported for SQLite/libSQL and ignored with one warning when set |
| `CACHE_TYPE` | First-run cache type (`valkey`, `redis`, `memory`, or `none`) |
| `CACHE_HOST` | First-run cache host or `unix:///path/to/valkey.sock` socket URL |
| `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, `CACHE_PASSWORD` | First-run cache port, database index, ACL user, and password; password is saved to `secrets.yml` |
| `CACHE_URL` | First-run `valkey://`, `redis://`, or `unix://` cache URL; credentials are saved to `secrets.yml` |
| `I2P_ENABLED` | First-run seed for `server.i2p.enabled`; ignored after configuration is created |

For a remote `libsql` database, the optional SQLite read cache is configured
under `server.database.cache`. It is disabled by default. When enabled, it uses
`{data_dir}/db/cache.db`, synchronizes every `30s`, and treats rows older than
`1h` as stale. `offline_mode` defaults to `true` when the cache is enabled;
the cache remains read-only and never stores `app_secrets`, audit rows, or
per-request counters. Tables with `updated_at` use a stored watermark to fetch
changed rows; tables without it are read in full on each sync. Every sync
reconciles remote deletions in one local transaction. The remote database
remains authoritative for writes. A committed write refreshes the cache before
the next read; if refresh fails, cached rows are cleared so stale values cannot
be served. Cache files are derived data and are rebuilt after remote restore.

```yaml
server:
  database:
    driver: libsql
    url: ${DATABASE_URL}
    cache:
      enabled: true
      path: "{data_dir}/db/cache.db"
      sync_interval: 30s
      offline_mode: true
      max_age: 1h
```

For `server.cache`, configure either `url` or the individual `host`/`port`/
`username`/`password` fields. A URL combined with any individual connection
field is rejected during startup. Clear the individual fields when switching
an existing configuration to a URL.

Cache TLS files named by `server.cache.tls_ca`, `tls_cert`, and `tls_key` are
resolved inside `{config_dir}/ssl/`. Backups include only those referenced
files and restore them with private permissions.

SMTP environment variables override the corresponding email settings when
non-empty, as explicitly documented by the startup contract:

| Variable | Description |
|---|---|
| `SMTP_HOST` | SMTP server name or address |
| `SMTP_PORT` | SMTP server port; invalid or non-positive values log a warning and fall back to the configured port, or 587 if unset |
| `SMTP_USERNAME` | SMTP authentication username |
| `SMTP_PASSWORD` | SMTP authentication password |
| `SMTP_TLS` | SMTP TLS mode |
| `SMTP_FROM_NAME` | Sender display name |
| `SMTP_FROM_EMAIL` | Sender email address |

Set `server.baseurl` or `BASEURL` when the reverse proxy publishes VidVeil
under a path such as `/app`. Server-rendered navigation, forms, and assets
retain that prefix. Trusted proxy prefix headers take precedence when the
immediate proxy is configured in `server.trusted_proxies`.

### CLI environment variables

Read by the CLI rather than the server configuration tree:

| Variable | Description |
|---|---|
| `VIDVEIL_LANG` | Language tag sent as the `Accept-Language` request header (set by the `--lang` flag). Invalid or empty values send no header, letting the server use its default locale |

### Environment configuration scope

The server reads only the named environment variables listed above and in its
startup contract. There is no generic `VIDVEIL_{SECTION}_{KEY}` mapping.
`DB_TYPE`, `DB_HOST`, `DB_TOKEN`, `DATABASE_DRIVER`, `DATABASE_URL`, the
`CACHE_*` variables, `APPLICATION_NAME`, `APPLICATION_TAGLINE`, and
`I2P_ENABLED` seed a fresh installation once; later starts use the persisted
configuration. Runtime path, network, and SMTP variables retain their
documented runtime behavior. CLI flags take precedence where the startup
contract defines them.

## Complete `server.yml` defaults

The configuration tree below lists every serialized setting and its current
default. First-run generated values are shown as placeholders: the server
creates credentials and detects machine-specific values at runtime. Leave
`server.token` and `server.security.encryption_key` as generated in the live
configuration; never copy a placeholder value into a deployed server.

Privacy collection, usage, and security text is built into VidVeil. Extend the
privacy page through `server.branding.content.privacy`; deployment-specific
sharing, retention, cookie, and third-party details remain under
`server.privacy`.

```yaml
server:
  port: <random unused 64xxx>
  fqdn: <detected at runtime>
  address: '[::]'
  baseurl: /
  api_version: v1
  mode: production
  pages:
    contact:
      enabled: true
      captcha: simple
      captcha_site_key: ""
      captcha_secret_key: ""
      success_message: "Thank you for your message. We'll respond soon."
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
      content: 'VidVeil searches across configured video engines. Search with a phrase, use bang shortcuts such as `!ph`, and manage saved engines and display options under `/server/preferences`.'
      mcp: 'VidVeil searches across 27 registered video engines by default and streams results as they respond. Use `searchVideos` for a phrase, optionally with a bang such as `!ph` to target Pornhub; use `listEngines` to inspect engine availability, `listBangs` to discover shortcuts, and `autocompleteBangs` to find matching shortcuts or suggestions. For example: search for ocean sunsets with `!ph`, then compare the returned titles and source engines. Favorites are private owner resources; use a linked token for automation and never share a primary or operator token.'
    terms:
      content: ""
  tokens:
    max_linked: 25
    cookie_max_age: 1y
    idle_purge_days: 0
  token: <generated on first run>
  branding:
    title: Vidveil
    tagline: Privacy-first video search
    description: Privacy-respecting adult video search
    logo: ""
    favicon: ""
    refresh_interval: 24h
  pidfile: true
  daemonize: false
  contact:
    admin:
      email: admin@<detected domain>
    security:
      email: security@<detected domain>
    abuse:
      email: ""
    dpo:
      name: ""
      email: ""
    general:
      email: ""
  notifications:
    webui:
      position: top-right
      duration: 3
      warning_duration: 5
    email:
      smtp:
        host: ""
        port: 587
        username: ""
        password: ""
        tls: auto
      from:
        name: ""
        email: no-reply@<detected domain>
      events:
        startup: false
        shutdown: false
        backup_complete: false
        backup_failed: true
        ssl_expiring: true
        ssl_renewed: false
        ssl_renewal_failed: true
        security_alert: true
        ip_blocked: false
        scheduler_error: true
        update_available: false
        update_installed: true
        update_failed: true
        update_staged: true
    database_error:
      enabled: true
      failures: 3
      repeat: 24h
    disk_low:
      enabled: true
      threshold_percent: 85
      repeat: 24h
  scheduler:
    timezone: America/New_York
    catch_up_window: 1h
    tasks:
      database_check:
        schedule: '@every 1m'
        enabled: true
      disk_check:
        schedule: '@every 5m'
        enabled: true
      backup_daily:
        schedule: "0 2 * * *"
        enabled: true
        timeout: 1h
      backup_hourly:
        schedule: '@hourly'
        enabled: false
      ssl_renewal:
        schedule: "0 3 * * *"
        enabled: true
      security_cleanup:
        schedule: "30 3 * * *"
        enabled: true
      ip_block_cleanup:
        schedule: '@every 1m'
        enabled: true
      blocklist_update:
        schedule: "0 4 * * *"
        enabled: true
        retry_on_fail: true
        retry_delay: 1h
      cve_update:
        schedule: "0 5 * * *"
        enabled: true
        retry_on_fail: true
        retry_delay: 1h
      geoip_update:
        schedule: "0 3 * * 0"
        enabled: true
        retry_on_fail: true
        retry_delay: 1h
      healthcheck_self:
        schedule: '@every 5m'
        enabled: true
      health_probe:
        schedule: '@every 30s'
        enabled: true
      keyserver_retry:
        schedule: '@every 15m'
        enabled: true
      public_ip_refresh:
        schedule: '@every 12h'
        enabled: true
      log_rotation:
        schedule: "0 0 * * *"
        enabled: true
      token_cleanup:
        schedule: '@every 15m'
        enabled: true
      tor_health:
        schedule: '@every 10m'
        enabled: true
      i2p_health:
        schedule: '@every 10m'
        enabled: true
      update_check:
        schedule: "0 6 * * *"
        enabled: true
  ssl:
    enabled: false
    cert_path: ""
    letsencrypt:
      enabled: false
      domain: ""
      email: ""
      challenge: http-01
      dns_provider: ""
      dns_credentials: {}
  metrics:
    enabled: true
    root:
      enabled: true
    auth:
      allow_unauthenticated: false
      tokens:
        prometheus: ""
        grafana: ""
        loki: ""
    include_system: true
    include_runtime: true
    duration_buckets:
      - 0.001
      - 0.005
      - 0.01
      - 0.025
      - 0.05
      - 0.1
      - 0.25
      - 0.5
      - 1
      - 2.5
      - 5
      - 10
    size_buckets:
      - 100
      - 1000
      - 10000
      - 100000
      - 1e+06
      - 1e+07
  logs:
    level: info
    defaults:
      custom: ""
      rotate: weekly,50MB
      keep: none
    debug:
      enabled: false
      format: text
    access:
      enabled: false
      format: apache
      rotate: monthly
    server:
      enabled: false
      format: text
    error:
      enabled: false
      format: text
    audit:
      enabled: true
      format: json
      rotate: daily
      compress: false
      events:
        configuration: true
        security: true
        backup: true
        server: true
      include_user_agent: true
    security:
      enabled: true
      format: fail2ban
    auth:
      enabled: true
      format: syslog
    app:
      enabled: true
      format: logfmt
    remote:
      loki:
        enabled: false
        push_url: ""
        tenant_id: ""
        auth:
          type: none
          bearer_token: ""
          username: ""
          password: ""
        labels:
          service: "vidveil"
          environment: ""
        batch_size: 1000
        flush_interval: 1s
        queue_capacity: 10000
      syslog:
        enabled: false
        address: ""
        transport: udp
        app_name: "vidveil"
        facility: user
        tls:
          verify_peer: true
          ca_file: ""
          client_cert_file: ""
          client_key_file: ""
  rate_limit:
    read:
      requests: 120
      window: 60
    write:
      requests: 10
      window: 60
    health:
      requests: 120
      window: 60
    strict:
      requests: 10
      window: 900
    auth_failures:
      requests: 5
      window: 900
    global_burst: 240
  limits:
    max_body_size: 10MB
    # Optional override; omit to use max(32, min(4096, logical CPUs × 64)).
    # max_active_requests: 128
    read_timeout: 30s
    write_timeout: 30s
    idle_timeout: 120s
  compression:
    enabled: true
    level: 5
    types:
      - text/html
      - text/css
      - text/javascript
      - application/json
      - application/xml
  trusted_proxies:
    additional: []
  security_headers:
    enabled: true
    hsts: true
    hsts_max_age: 31536000
    x_frame_options: SAMEORIGIN
    x_content_type_options: nosniff
    x_xss_protection: 1; mode=block
    referrer_policy: strict-origin-when-cross-origin
  cors:
    allowed_origins:
      - '*'
    allow_credentials: true
    max_age: 86400
  session:
    cookie_name: session_id
    max_age: 2592000
    secure: auto
    http_only: true
    same_site: strict
  database:
    driver: sqlite
    url: "{data_dir}/db/server.db"
    token: ""
    cache:
      enabled: false
      path: "{data_dir}/db/cache.db"
      sync_interval: 30s
      max_age: 1h
  cache:
    type: memory
    url: ""
    host: localhost
    port: 6379
    username: ""
    password: ""
    db: 0
    tls: false
    tls_skip_verify: false
    pool_size: 10
    min_idle: 2
    timeout: 5
    prefix: 'vidveil:'
    ttl: 30
  geoip:
    deny_countries: []
    allow_countries: []
    unknown_behavior: allow
    tor_behavior: allow
    presets: {}
    content_restrictions: {}
  security:
    allowlist: []
    blocked_ips: []
    abuse_detection:
      request_flood:
        multiplier: 10
        window: 60s
        block_duration: 1h
      auto_block_ip: true
      auto_alert: true
    blocklists:
      enabled: true
      auto_update: true
      action: reject
      reject_message: ""
      log_blocked: true
      extra_sources: []
    encryption_key: <generated on first run>
  backup:
    retention:
      max_backups: 1
      keep_weekly: 0
      keep_monthly: 0
      keep_yearly: 0
      max_total_size: 10%
    encryption:
      enabled: false
  maintenance:
    self_healing:
      retry_interval: 30s
      max_attempts: 0
    cleanup:
      disk_threshold: 90
      log_retention_days: 7
    notify:
      on_enter: true
      on_exit: true
  restore:
    max_archive_size: 20GB
    max_expanded_size: 50GB
    max_files: 1000000
    max_path_length: 4096
  compliance:
    gdpr: false
    ccpa: false
    hipaa: false
    soc2: false
    pci_dss: false
    iso27001: false
    fedramp: false
    lgpd: false
    pipeda: false
    appi: false
    pdpa: false
  tor:
    binary: ""
    use_network: false
    allow_user_ip_forward: true
    startup_timeout: 60
    max_circuits: 32
    circuit_timeout: 60
    bootstrap_timeout: 180
    safe_logging: true
    max_streams_per_circuit: 100
    close_circuit_on_stream_limit: true
    bandwidth_rate: 1 MB
    bandwidth_burst: 2 MB
    max_monthly_bandwidth: 100 GB
    num_intro_points: 3
    virtual_port: 80
    onion_address: ""
    contact_email: ""
  i2p:
    # This example explicitly disables I2P; omit the key for the runtime default.
    enabled: false
    expose: false
    binary: ""
    sam_address: 127.0.0.1:7656
    virtual_port: 80
    inbound_length: 3
    outbound_length: 3
    inbound_quantity: 5
    outbound_quantity: 5
    signature_type: 7
    bootstrap_timeout: 300
  healthz:
    root:
      enabled: false
  seo:
    keywords: []
    author: ""
    og_image: ""
    twitter_handle: ""
    verification:
      google: ""
      bing: ""
      yandex: ""
      baidu: ""
      pinterest: ""
      facebook: ""
      custom: []
    sitemap:
      max_urls: 50000
      include_images: false
    feed:
      max_items: 50
      title: ""
  update:
    branch: stable
    auto_install: false
    defer_days: 0
    cli_min_version: ""
  tracking:
    type: ""
    id: ""
    url: ""
  privacy:
    consent:
      show_until_acknowledged: true
      message: This site uses essential cookies and, with your consent, preference and analytics cookies. You can change your choice at any time.
      message_if_sold: This site uses essential cookies and, with your consent, preference and analytics cookies. Your data may be shared with or sold to third parties as described in our Privacy Policy.
      policy:
        url: /server/privacy
        text: Privacy Policy
      buttons:
        decline: Decline
        accept: Accept
      show_preferences: true
      preferences_text: Manage Preferences
    data:
      sold: false
      stored_on_server: true
      sharing:
        - condition: analytics
          when: Tracking configured and user consents
          data: Anonymized page views, browser type, and country
        - condition: email
          when: SMTP configured for sending emails
          data: Email address and message content
        - condition: user_initiated
          when: User explicitly shares content
          data: The content the user chooses to share
    retention:
      period: Favorites remain until you delete them with your owner token. Preferences are stored in browser cookies. Operational logs are kept for up to 30 days. Anonymized analytics data may be retained for up to 12 months when tracking is configured.
      export_available: true
      deletion_available: true
    cookies:
      essential:
        enabled: true
        description: 'Required for the site to function: age acknowledgement, cookie consent state and CSRF protection.'
      preferences:
        enabled: true
        description: Remember your theme, language and search settings between visits.
      analytics:
        enabled: false
        description: Measure aggregate usage of the site.
        description_suffix_not_sold: This data is anonymized and never sold.
        description_suffix_sold: This data may be shared with third parties.
    third_party:
      services: []
data:
  security_dir: "{data_dir}/security"
  cve:
    source: https://services.nvd.nist.gov/rest/json/cves/2.0
    filter_by_cpe: false
  trivy:
    enabled: false
    source: ghcr.io/aquasecurity/trivy-db:2
web:
  ui:
    theme: dark
    # Brand color as #RRGGBB; invalid values are ignored and low contrast is adjusted per theme.
    accent: ""
  reports:
    # Weighted sliding-window limit shared across browser report endpoints and report types.
    rate_limit_per_minute: 60
    # Short-window ceiling; both limits apply simultaneously.
    rate_limit_per_ip_burst: 10
  announcements:
    enabled: true
    messages: []
  robots:
    allow:
      - /
    deny:
      - /search
      - /api/
  security:
    contact: security@1b3383a9067e
    expires: ""
    pgp_key_url: ""
    keyservers:
      - keys.openpgp.org
    publish_pgp_key: false
    report_url: ""
    disclosure_window_days: 90
    policy: ""
  csp:
    enabled: true
    mode: enforce
    script_src_extra: ""
    style_src_extra: ""
    img_src_extra: ""
    font_src_extra: ""
    connect_src_extra: ""
    frame_src_extra: ""
    form_action_extra: ""
    script_src_override: ""
    style_src_override: ""
    reports_enabled: true
    reports_sample_rate: 1
  csrf:
    enabled: true
    secure: auto
    exempt_paths:
      - /api/v1/webhooks/*
  footer:
    custom_html: ""
  headers:
    honor_dnt: false
  llms:
    include_endpoints: true
    include_schemas: false
    custom_sections: []
search:
  default_engines: []
  concurrent_requests: 10
  engine_timeout: 15
  results_per_page: 50
  max_pages: 10
  min_duration_seconds: 600
  min_relevance_score: 10
  filter_premium: true
  spoof_tls: false
  age_verification:
    enabled: true
    cookie_days: 30
  custom_terms: []
  ai_filter:
    enabled: true
    allow_user_override: true
    keywords:
      - ai generated
      - ai-generated
      - ai porn
      - ai-porn
      - deepfake
      - deep fake
      - deep-fake
      - ai model
      - ai celebrity
      - ai fake
      - generated porn
      - synthetic
      - artificially generated
      - neural network
      - machine learning porn
      - fake celebrity
      - celebrity deepfake
  engine_timeouts: {}
  engine_request_interval: 0
  engine_request_intervals: {}
  thumbnail_cache_ttl: 1440
  detail_enrichment:
    enabled: false
    max_results: 5
    timeout: 2
engines:
  useragent:
    os: windows
    version: "11"
    browser: chrome
    browser_version: "131"
```

`server.scheduler.tasks.database_check.schedule` and `server.scheduler.tasks.disk_check.schedule` are the cadence settings for notification checks. Disabling the corresponding notification trigger also disables its scheduler task. `health_probe` independently refreshes cached health checks every 30 seconds and cannot be disabled.

`server.maintenance.self_healing.retry_interval` controls the recovery retry
schedule. `max_attempts: 0` means retries continue without a limit; a positive
value stops retries after that many failed recovery attempts and leaves the
server in read-only maintenance mode. Health status reports self-healing as
disabled and exhausted with no next attempt, and the audit log records
`server.self_healing_exhausted`. After correcting the cause, restart the service
to reset the attempt count and resume recovery. Disk-pressure cleanup starts at `disk_threshold`, removes logs older than
`log_retention_days` and project temporary files older than 24 hours, then
applies the configured `server.backup.retention` policy. Maintenance entry and
recovery notifications are controlled independently by `notify.on_enter` and
`notify.on_exit`.

Enabled blocklist sources with no valid loaded data are fetched during startup
even when `server.security.blocklists.auto_update` is `false`; that setting
disables scheduled refreshes after the first usable copy is loaded. A failed
first fetch leaves the source check degraded and does not prevent startup.

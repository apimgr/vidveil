# Server Configuration

VidVeil has no server settings page. Configure the server in `server.yml` and
restart or reload the service as supported by the setting. See the
[configuration guide](../configuration.md) for keys, defaults, and environment
variable precedence. The companion [client CLI reference](../cli.md) covers the
separate `vidveil-cli` binary.

## Server CLI

The `vidveil` server binary also provides service, maintenance, scheduler,
update, and Tor commands. Run `vidveil --help` for the complete current option
list. Run `vidveil --service --help` or `vidveil --maintenance --help` for
detailed command-group usage.

```text
vidveil [options]

Common options:
  --help, --version, --status
  --mode <production|development|debug>
  --config <dir> --data <dir> --cache <dir> --log <dir> --backup <dir>
  --pid <file> --address <addr> --port <port> --baseurl <path>
  --daemon[=BOOL] --debug[=BOOL] --color <auto|yes|no> --lang <code>
  --shell <completions|init|help>
  --service <command>
  --maintenance <command>
  Maintenance commands: backup, restore, update, mode, setup, pgp, security,
    secret, token, data, compliance, scheduler, email, tor
  --maintenance scheduler <list|show|run|enable|disable|history>
  --update [check|yes|branch <stable|beta|devel>]
  tor <command>
```

`--daemon` and `--debug` accept the shared truthy/falsy values when an explicit
value is supplied (for example, `--daemon=false`). An explicit `--daemon=false`
keeps a manual start in the foreground even when `server.daemonize` is `true`.
Invalid values are ignored with a warning so lower-priority configuration can
apply.

Service installation and management use `vidveil --service <command>`.
Maintenance operations use `vidveil --maintenance <command>`; task schedules
and task enablement are managed with the scheduler subcommands. Commands that
change server state require the operator token or root authorization as
specified by the command's help.

### Legacy security report adoption

An installation with the pre-PART-11 SQLite `security_reports` schema must be
adopted once before starting the new server. Take and verify a database backup
using the [backup procedure](backup.md), stop the old server, then run this
command as root or with the operator token:

```sh
vidveil --maintenance security adopt-legacy
```

The command reads the existing installation secret and configured encryption
key, encrypts legacy report and contact data into the canonical schema, and
swaps the table in one transaction. Keep the old server stopped until the
command succeeds; then start the new server. It is a no-op when the canonical
schema is already present. The command does not run schema migrations and does
not generate or replace missing secrets. This one-time adoption is for local
SQLite databases; other configured database drivers return an error.

### Email Notifications

Email templates are embedded in the server binary and can be overridden with
files under `{config_dir}/template/email/`. There is no web editor; edit the
files and let the server reload them. Remove an override to return to its
embedded default.

Check SMTP delivery with `vidveil --maintenance email test [--to ADDRESS]`.
Without `--to`, the test recipient is `notify.email.reply_to`. The command
requires an available SMTP transport and sends a real test message. Preview and
validate every template without sending mail with:

```sh
vidveil --maintenance email test --dry-run
```

The preview prints each subject and body with sample values. An unknown
template variable blocks that override from loading and makes the dry run exit
with status `65`; the embedded template remains active.

`vidveil --service reload` asks the installed service manager to reread its
service definition. It does not signal or restart the running server. Systemd
uses `systemctl daemon-reload` (or `systemctl --user daemon-reload` for a user
service). OpenRC, runit, s6, SysV init, and BSD `rc.d` need no reload command;
the definition is read at the next start. On launchd, the updated plist applies
at the next start because unloading a job would stop it. Windows reports that
the Service Control Manager has no reload operation. The command reports an
error when no service is installed or when run in a container.

On every root startup, the server also regenerates an installed, app-owned
service definition and writes it only when its contents differ. Systemd and s6
reload their definition metadata after a change; no startup path restarts the
running service. A missing definition is never installed automatically.
Operator customizations belong in the service manager's override mechanism,
such as a systemd drop-in, and are left untouched.

## Server Self-Updates

Use `vidveil --update check` to inspect the configured release channel and
`vidveil --update yes` to download, verify, and install an available release.
The server has no manual rollback command. After a verified replacement, the
new binary must pass its startup readiness check; if it fails before readiness,
the next recovery start restores the previous verified binary. System installs
recover through the elevated startup flow; per-user installs recover as the
installing UID through the user's service manager or its one-shot next-start
marker.

A system-installed Unix binary is updated through the privileged staged
startup flow. A user-installed binary can be updated only when the current
user owns both the executable and its writable install directory; the command
does not elevate privileges. Windows services do not install automatically.
Run `vidveil --update yes` from an elevated prompt for a Windows system
installation. For Windows per-user installs, run the update unelevated from the
installing account. The updater supervises readiness and handles finalization
or rollback for both Windows service and per-user installations.

`vidveil --status` prints the server, Tor, and I2P status when the server is
healthy and exits with status `0`. A stopped, starting, degraded, or unhealthy
server writes the reason to stderr and exits with status `1`.

MCP is always enabled at `/api/{api_version}/server/mcp`, `/api/mcp`, and
`/mcp`. Every MCP request requires a valid API Bearer token, including calls to
public API tools. Use a linked owner token for owner-scoped tools; the operator
token (`server.token`) also reveals operator-only tools. Never give MCP clients
the primary owner token or the operator token. AI-agent discovery is served at `/.well-known/llms.txt` and
`/llms.txt`; its endpoint list is generated from OpenAPI and can be adjusted
with `web.llms` settings. See the [REST API guide](../api/rest.md) for routes
and the [configuration guide](../configuration.md) for YAML options.
The MCP connection guide is at `/server/help/mcp`; its VidVeil-specific
instructions come from `page.help.mcp`.
The `/server/help` guide content is configured with `page.help.content`
as shared Markdown or a language map. Locale selection uses the exact request
language, then `default`, then the built-in help content. The same
localized Markdown source is returned by `GET /api/{api_version}/server/help`;
see the [configuration guide](../configuration.md) for an example.

The standard server pages are server-rendered at `/server/about`,
`/server/privacy`, `/server/dpo`, `/server/help`, `/server/help/mcp`,
`/server/terms`, `/server/security`, `/server/security/policy`,
`/server/security/thanks`, `/server/security/report/{tracking_id}`,
`/server/contact`, `/server/preferences`, `/server/preferences/tokens`,
`/server/preferences/sync`, `/server/preferences/sync/import`, and
`/server/healthz`. The sync import route applies a code or supported direct
preference values from its query string, then redirects to a clean URL.
Interactive API references are at
`/server/docs/swagger` and `/server/docs/graphql`. Their API routes and
configuration are documented in the [REST API guide](../api/rest.md),
[integrations guide](../integrations.md), and [configuration guide](../configuration.md).

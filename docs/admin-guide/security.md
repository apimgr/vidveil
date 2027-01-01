# Operator Security

There is no admin web UI or operator account login. Operator-only endpoints
and sensitive maintenance operations use the server-wide `server.operator_token` from
`secrets.yml` or root authorization where specified; the token is not generated
or managed through a web page.

See [Security](../security.md) for the threat model,
[Configuration](../configuration.md) for protected settings, and the
[server guide](server.md) for maintenance commands.

## Tor Operations

Manage the server-owned Tor process with the `vidveil --maintenance tor`
commands. Run them as root to read the operator token from the protected
configuration, or as another user to enter the token at the hidden interactive
prompt. The token is not accepted as a command-line argument.

```sh
vidveil --maintenance tor status
vidveil --maintenance tor validate
vidveil --maintenance tor restart
vidveil --maintenance tor regenerate
vidveil --maintenance tor vanity start <prefix> [--workers N]
vidveil --maintenance tor vanity stop
vidveil --maintenance tor vanity apply [address]
vidveil --maintenance tor import-keys <path>
```

Address regeneration, vanity address application, and key import prompt before
replacing the current onion identity. Append `--yes` to those commands to
confirm without an interactive prompt.

Status and validation can read local state when the server is stopped. Restart,
regenerate, vanity operations, and key import require the server to be running
because it owns the Tor process. Tor control routes are internal loopback
endpoints protected by the operator token; they are not public REST API routes.
See [Configuration](../configuration.md#tor) for Tor settings.

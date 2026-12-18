# VidVeil

**Privacy-respecting adult video meta search engine**

VidVeil aggregates results from adult video sites without user accounts or server-side per-visitor search history. Recent searches are stored in the visitor's browser and require JavaScript; they are unavailable when JavaScript is disabled. Privacy-filtered query text and timestamps may also appear in public recent-search feeds. Configured access logs may include request paths, IP addresses, and other request metadata; custom formats can include query strings. Optional analytics require operator configuration and visitor consent.

## Quick Start

### Docker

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

Open `http://172.17.0.1:64580` from your machine. If that address is not available
in your environment, publish the container on an address reachable from your
browser.

### Binary

```bash
curl -q -LSsfO https://github.com/apimgr/vidveil/releases/latest/download/vidveil-linux-amd64
chmod +x vidveil-linux-amd64
./vidveil-linux-amd64
```

The server and CLI releases support Linux, macOS, Windows, and FreeBSD on amd64 and arm64. See the [complete artifact list](installation.md#release-artifacts).

## Configuration

Default config file locations:

- Linux (root): `/etc/apimgr/vidveil/server.yml`
- Linux (user): `~/.config/apimgr/vidveil/server.yml`
- macOS (system): `/Library/Application Support/apimgr/vidveil/server.yml`
- macOS (user): `~/Library/Application Support/apimgr/vidveil/server.yml`
- Windows (system): `%ProgramData%\apimgr\vidveil\config\server.yml`
- Windows (user): `%AppData%\apimgr\vidveil\server.yml`
- Docker: `/config/vidveil/server.yml`

See [Configuration](configuration.md) for details.

## Documentation

- [Installation](installation.md)
- [Docker](getting-started/docker.md)
- [Search Guide](user-guide/search.md)
- [Preferences](user-guide/preferences.md)
- [Translating](translating.md)
- [REST API](api/rest.md)
- [API overview](api.md)
- [GraphQL](api/graphql.md)
- [API authentication](api/authentication.md)
- [CLI Reference](cli.md)
- [Configuration](configuration.md)
- [Security](security.md)
- [Integrations](integrations.md)
- [Administration](admin.md)
- [Development](development.md)

## Features

- Search across 27 registered video engines, with results streamed as sources respond.
- Use engine bang shortcuts, autocomplete, related searches, filters, and sorting.
- Keep search history and visitor preferences in the browser; search history requires JavaScript, and there are no named user accounts.
- Install VidVeil as a PWA and read eligible public information pages offline; private pages and form submissions remain online-only.
- Save private favorites under an anonymous owner token and use linked tokens for API clients.
- Use REST, GraphQL, OpenAPI, and MCP interfaces, plus the companion `vidveil-cli`.
- Reach the service through its public listener, Tor hidden service, or the optional I2P eepsite.

## Project Links

- [Source repository](https://github.com/apimgr/vidveil)
- [Official site](https://x.scour.li)
- OpenAPI UI: `/server/docs/swagger`
- GraphiQL explorer: `/server/docs/graphql`

## License

MIT License - see [LICENSE.md](https://github.com/apimgr/vidveil/blob/main/LICENSE.md)

# Architecture Overview

VidVeil is a server-rendered Go web application with a companion CLI client.

## Major Components

- **Public Web UI**: Go templates rendered by the server
- **Operator management**: server configuration through `server.yml` and CLI maintenance; protected API endpoints provide only their documented operational actions
- **REST / GraphQL / OpenAPI**: machine-facing interfaces exposed by the same server
- **Search Engine Services**: engine adapters, result merging, filtering, and SSE streaming
- **CLI Client**: `vidveil-cli` for terminal and scripting workflows

## Repository Structure

```text
vidveil/
├── src/
│   ├── main.go
│   ├── app/
│   ├── client/
│   ├── common/
│   ├── config/
│   ├── graphql/
│   ├── mode/
│   ├── paths/
│   ├── server/
│   ├── specgen/
│   └── swagger/
├── docker/
├── docs/
├── tests/
├── AI.md
├── README.md
├── Makefile
└── go.mod
```

## Request Flow

1. Browser, CLI, or API client sends a request.
2. The server routes it through middleware and handlers.
3. Search, operator, Tor, scheduler, and related services perform the work.
4. The response is rendered as HTML, JSON, SSE, or plain text depending on the route and request headers.

## Build and Packaging

- Go compilation is run through Docker-backed Makefile targets
- Runtime container assets live under `docker/`
- Cross-platform binaries are produced under
  `${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil/go/bin/`; release artifacts use
  the matching `go/release/` directory under the same project temp root.

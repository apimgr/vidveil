# Docker

## Quick Start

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

## Docker Compose

```bash
mkdir -p "$HOME/vidveil-deployment"
cd "$HOME/vidveil-deployment"
curl -q -LSsfO https://raw.githubusercontent.com/apimgr/vidveil/main/docker/docker-compose.yml
docker compose up -d
```

## Runtime Volumes

VidVeil uses two runtime volume roots in compose-based deployments:

| Local Path | Container Path | Purpose |
|---|---|---|
| `./volumes/config` | `/config` | Configuration root |
| `./volumes/data` | `/data` | Data and logs root |

The VidVeil config file inside the container is `/config/vidveil/server.yml`.

## Development and Test Compose Files

- `docker/docker-compose.yml` - production-oriented compose
- `docker/docker-compose.dev.yml` - development workflow
- `docker/docker-compose.test.yml` - automated testing workflow

Run the optional test Compose stack with `./tests/compose.sh`. It selects an
unused local port in the 64xxx range and keeps configuration, data, and Compose
state in a project-scoped temporary directory. `./tests/run_tests.sh` remains
the Docker-only basic tier and runs `tests/docker.sh`.

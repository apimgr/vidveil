# Installation

## Recommended Paths

### Docker Compose

```bash
mkdir -p "$HOME/vidveil-deployment"
cd "$HOME/vidveil-deployment"
curl -q -LSsfO https://raw.githubusercontent.com/apimgr/vidveil/main/docker/docker-compose.yml
docker compose up -d
```

### Docker Run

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

### Binary Download

```bash
curl -q -LSsfO https://github.com/apimgr/vidveil/releases/latest/download/vidveil-linux-amd64
chmod +x vidveil-linux-amd64
./vidveil-linux-amd64
```

#### Installer Script

From a local repository checkout on Linux, macOS, or FreeBSD (amd64 or arm64),
the installer detects the current OS and architecture, downloads the latest
server and CLI releases, verifies both against the release `checksums.txt`,
and installs them in `/usr/local/bin`:

```bash
git clone https://github.com/apimgr/vidveil.git
cd vidveil
bash scripts/install.sh
```

The script accepts no options. It requires `curl`, `tar`, and `sha256sum` or
`shasum`; it uses `sudo` when `/usr/local/bin` is not writable. Temporary
downloads use `$TMPDIR` or `~/.local/tmp`. Use the artifact download steps above
for Windows or when installing to a custom directory.

#### Release Artifacts

Both the `vidveil` server and `vidveil-cli` client are published for all supported platforms:

| Platform | Server artifact | CLI artifact |
|---|---|---|
| Linux amd64 | `vidveil-linux-amd64` | `vidveil-cli-linux-amd64` |
| Linux arm64 | `vidveil-linux-arm64` | `vidveil-cli-linux-arm64` |
| macOS amd64 | `vidveil-darwin-amd64` | `vidveil-cli-darwin-amd64` |
| macOS arm64 | `vidveil-darwin-arm64` | `vidveil-cli-darwin-arm64` |
| Windows amd64 | `vidveil-windows-amd64.exe` | `vidveil-cli-windows-amd64.exe` |
| Windows arm64 | `vidveil-windows-arm64.exe` | `vidveil-cli-windows-arm64.exe` |
| FreeBSD amd64 | `vidveil-freebsd-amd64` | `vidveil-cli-freebsd-amd64` |
| FreeBSD arm64 | `vidveil-freebsd-arm64` | `vidveil-cli-freebsd-arm64` |

The optional desktop client is published separately as `vidveil-cli-gui-{os}-{arch}`
for Linux, macOS, and Windows on amd64 and arm64. It uses the platform graphics
loader and is not a replacement for the static `vidveil-cli` artifact. The GUI
build appends `.exe` on Windows and is not available for FreeBSD.

Download the matching artifact from the [latest release](https://github.com/apimgr/vidveil/releases/latest).

## Build From Source

Local builds use the repository Makefile and Docker-backed Go toolchain:

```bash
git clone https://github.com/apimgr/vidveil.git
cd vidveil
make build
```

Debug server and CLI binaries for all 8 supported OS/architecture pairs are
written to `$PROJECT_TMP_DIR/go/bin/`, where
`PROJECT_TMP_DIR=${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil`. For local
production artifacts and checksums, run `make release`; they are written to
`$PROJECT_TMP_DIR/go/release/`. This does not tag or publish a release.

## Service Installation

The service-install examples below are operator actions on the target machine,
not commands for AI to run during development.

### Linux (systemd)

On Linux, `--service --install` detects the available service manager in this
order: systemd, OpenRC, runit, s6, then supported SysVinit. The command creates
the matching definition and enables the service; the example below shows the
systemd case.

```bash
sudo cp vidveil-linux-amd64 /usr/local/bin/vidveil
sudo vidveil --service --install
```

### macOS (launchd)

```bash
sudo cp vidveil-darwin-amd64 /usr/local/bin/vidveil
sudo vidveil --service --install
```

### BSD (rc.d)

```bash
sudo cp vidveil-freebsd-amd64 /usr/local/bin/vidveil
sudo vidveil --service --install
```

### Windows Service

Open PowerShell as Administrator, place the matching server binary in its
permanent installation directory, then install it as a Windows service:

```powershell
.\vidveil-windows-amd64.exe --service --install
```

The installer creates an automatic-start service under the
`NT SERVICE\vidveil` virtual service account, grants it access to its
configuration and data paths, and starts it. Use `vidveil --service --help` for
the available service commands.

## First Run

On first run VidVeil creates its config and data paths, initializes the database,
and prints the configuration file location. Operators configure the service in
`server.yml`; there is no web-based admin setup flow.

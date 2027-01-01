# Troubleshooting

Common issues and their solutions.

Commands below use `64893` as an example port. Replace it with `server.port`
from your `server.yml`; on first run, VidVeil selects and saves an available
port in the `64000`–`64999` range unless you choose one explicitly.

## Startup Issues

### Server won't start

**Symptoms:** Server exits immediately or shows error on startup.

**Check:**

1. **Port already in use:**
   ```bash
   # Check if port is in use
   lsof -i :64893

   # Use a different port
   vidveil --port 64894
   ```

2. **Permission denied:**
   ```bash
   # Ports below 1024 require root
   sudo vidveil --port 443

   # Or use a higher port
   vidveil --port 8443
   ```

3. **Missing configuration:**
   ```bash
   # Check config directory
   vidveil --config /path/to/config-dir

   # First startup creates server.yml automatically inside that directory
   vidveil --config /path/to/config-dir --port 64893
   ```

### Database errors

**Symptoms:** `database is locked` or `no such table`

**Solutions:**

1. **Database locked:**
   ```bash
   # Another process may be using the database
   lsof ~/.local/share/apimgr/vidveil/db/server.db

   # Stop the stale process by PID
   kill <PID>
   ```

2. **Corrupted database:**
   ```bash
   # Backup and recreate
   mv ~/.local/share/apimgr/vidveil/db/server.db server.db.bak
   vidveil  # Will create new database
   ```

3. **Start with the current configuration schema:**
   The server checks the recorded spec version at startup. An install below
   the current reset cutoff starts with default configuration and databases;
   configure it again before relying on the service.

---

## Operator Access

VidVeil has no admin login, setup token, or admin web panel. Operators manage
settings in `server.yml` and use the CLI. For configuration and service
troubleshooting, see the [configuration guide](../configuration.md) and
[CLI reference](../cli.md). Operator-protected API endpoints require the
`server.operator_token` value from the protected `secrets.yml` file.

---

## Search Issues

### No search results

**Symptoms:** Searches return empty results

**Check:**

1. **Engine status:**
   - Check the engine list and health endpoints in the API documentation.

2. **Network issues:**
   ```bash
   # Test connectivity to engines
   curl -q -LSsfI https://www.pornhub.com
   ```

3. **Rate limiting:**
   - Check if you're being rate limited
   - Wait a few minutes and try again

### Slow searches

**Symptoms:** Searches take too long

**Solutions:**

1. **Review result caching:**
   - Review the relevant settings in `server.yml`.
   - Adjust the cache type and TTL for the deployment.

2. **Reduce engines:**
   - Disable slow or unreliable engines
   - Prioritize faster engines

3. **Check server resources:**
   ```bash
   # Monitor CPU/memory
   htop

   # Check disk I/O
   iotop
   ```

### Engine errors

**Symptoms:** Specific engines failing

**Check:**

1. **Engine website status:**
   - Site may be down or blocking
   - Check from different network

2. **Update engine:**
   - Update the VidVeil server with its documented `--update` command; search
     engines are included with the server release. The `vidveil-cli` updater
     updates only the companion client.

3. **View logs:**
   ```bash
   tail -f ~/.local/log/apimgr/vidveil/error.log
   ```

---

## SSL/TLS Issues

### Certificate errors

**Symptoms:** Browser shows certificate warnings

**Solutions:**

1. **Check certificate validity:**
   ```bash
   openssl s_client -connect your-domain.example:443 \
     -servername your-domain.example
   ```

2. **Renew certificate:**
   - Review the SSL settings in `server.yml` and the service logs.
   - Certificates managed under `{config_dir}/ssl/letsencrypt/{fqdn}/` renew automatically when they enter the renewal window. Certificates under `/etc/letsencrypt/` and `{config_dir}/ssl/local/{fqdn}/` are managed outside VidVeil and must be renewed by their owner.

3. **Check DNS:**
   ```bash
   dig your-domain.example
   # Ensure A/AAAA records point to server
   ```

### Let's Encrypt fails

**Symptoms:** Certificate renewal fails

**Check:**

1. **Port 80 accessible:**
   ```bash
   # Confirm the domain reaches VidVeil over HTTP; a made-up challenge token
   # normally returns 404 because tokens exist only during certificate issuance.
   curl -q -LSsfI --max-time 10 http://your-domain.example/
   ```
   For HTTP-01, allow inbound port 80 and ensure the reverse proxy forwards
   `/.well-known/acme-challenge/` requests to VidVeil unchanged. If issuance is
   active, test only the exact challenge token reported for that attempt.

2. **DNS propagation:**
   ```bash
   # For DNS-01 challenge
   dig _acme-challenge.your-domain.example TXT
   ```

3. **Rate limits:**
   - Let's Encrypt has rate limits
   - Wait and retry in 1 hour

---

## Performance Issues

### High CPU usage

**Symptoms:** Server using excessive CPU

**Solutions:**

1. **Check for runaway searches:**
   ```bash
   # Start the server with --debug (or DEBUG=true), then use its operator token.
   # See the Debug endpoints section below for setting SERVER_TOKEN safely.
   curl -q -LSsf -H "Authorization: Bearer ${SERVER_TOKEN}" \
     'http://127.0.0.1:64893/debug/pprof/goroutine?debug=2'
   ```

2. **Review rate limits:**
   - Review the rate-limit settings in `server.yml`.
   - Limits are always active; adjust the documented classes for the traffic pattern.

3. **Reduce concurrent engines:**
   - Lower max concurrent searches
   - Disable unnecessary engines

### High memory usage

**Symptoms:** Memory grows over time

**Solutions:**

1. **Clear cache:**
   - Search results use the configured cache and expire according to its TTL. Review the cache settings in `server.yml`; this release does not provide a web button to clear caches.

2. **Reduce cache size:**
   - Review the relevant settings in `server.yml`.
   - Lower cache max entries

3. **Restart server:**
   Run this on your machine yourself; an AI assistant must not execute machine
   service lifecycle commands.

   ```bash
   systemctl restart vidveil
   ```

### Slow page loads

**Symptoms:** Pages load slowly

**Check:**

1. **Database size:**
   ```bash
   ls -lh ~/.local/share/apimgr/vidveil/db/server.db
   ```
   - If large, inspect the database and service logs using the documented CLI tools.

2. **Log rotation:**
   - Review `log.*` rotation settings in `server.yml`
   - Restart the service if you need log files reopened immediately

---

## Docker Issues

### Container won't start

**Symptoms:** Container exits immediately

**Check logs** by listing the disposable container name and passing the selected
name to Docker. For a Compose deployment, use the `vidveil` service name:

```bash
docker ps --filter 'name=^vidveil-' --format '{{.Names}}'
docker logs <generated-container-name>
docker compose logs vidveil
```

**Common issues:**

1. **Volume permissions:**
   ```bash
   # The server prepares volume ownership at startup. Check the local
   # directories are writable by Docker and review the container logs.
   ```

2. **Port conflicts:**
   ```bash
   CONTAINER_NAME="vidveil-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)"
   docker run --rm --name "$CONTAINER_NAME" -p 172.17.0.1:64581:80 ghcr.io/apimgr/vidveil:latest
   ```

### Data persistence

**Symptoms:** Data lost after restart

**Solution:**

```bash
# Keep persistent volume directories outside the source checkout.
mkdir -p "$HOME/vidveil-deployment"
cd "$HOME/vidveil-deployment"
docker run -d \
  --name vidveil \
  -p 172.17.0.1:64580:80 \
  -v ./volumes/config:/config:z \
  -v ./volumes/data:/data:z \
  ghcr.io/apimgr/vidveil:latest
```

---

## Network Issues

### Behind reverse proxy

**Symptoms:** Wrong IP addresses, SSL issues

**Configuration:**

1. **Trust public proxies when needed:** loopback, private, link-local, and
   listen-subnet proxies are trusted automatically. Add only public proxy
   addresses or CIDRs to `additional`:
   ```yaml
   # server.yml
   proxy:
     trusted:
       - "203.0.113.10"
   ```

2. **Forward headers:**
    ```nginx
    # nginx.conf
    location / {
        proxy_pass http://127.0.0.1:64893;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
       proxy_set_header Host $host;
   }
   ```

VidVeil honors forwarding headers only when the immediate proxy is trusted.
Along with `X-Forwarded-Proto`, it accepts `X-Forwarded-Ssl`, `X-Url-Scheme`,
and `Front-End-Https: on` as HTTPS indicators. For the external port it checks
`X-Forwarded-Port` and then `X-Real-Port`; the request hostname and configured
listener are the next fallbacks. A request `Host` is used in generated URLs
only when it belongs to a configured domain, an inferred wildcard, a learned
trusted-proxy-supplied hostname, or the node's own identity while `DOMAIN` is
unset. Other domains fall back to the configured or detected public hostname.

### CORS errors

**Symptoms:** API calls blocked by browser

**Solution:**

```yaml
# server.yml
web:
  cors: "https://your-frontend.com"
```

---

## Logging & Debugging

### Enable debug logging

```bash
vidveil --debug
```

Or in config:

```yaml
server:
  mode: debug
log:
  level: debug
  debug:
    enabled: true
debug:
  pprof: true
  runtime_endpoints: true
```

### View logs

```bash
# All logs
tail -f ~/.local/log/apimgr/vidveil/server.log

# Errors only
tail -f ~/.local/log/apimgr/vidveil/error.log

# Access log
tail -f ~/.local/log/apimgr/vidveil/access.log

# Audit log
tail -f ~/.local/log/apimgr/vidveil/audit.log
```

### Debug endpoints

Available only when the server is started with `--debug` (or `DEBUG=true` in containerized runs):

Debug mode enables these routes but does not replace authentication. Every
debug request requires the operator token. Set `SERVER_TOKEN` from the
protected `server.operator_token` in `secrets.yml` without printing it or putting it in
shell history.

```bash
# Store diagnostic artifacts in the project-scoped temporary directory.
PROJECT_TMP_DIR="${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil"
mkdir -p "$PROJECT_TMP_DIR/runs"
PROFILE_DIR=$(mktemp -d "$PROJECT_TMP_DIR/runs/vidveil-XXXXXX")

# CPU profile
curl -q -LSsf -H "Authorization: Bearer ${SERVER_TOKEN}" -o "$PROFILE_DIR/cpu.prof" http://127.0.0.1:64893/debug/pprof/profile

# Memory profile
curl -q -LSsf -H "Authorization: Bearer ${SERVER_TOKEN}" -o "$PROFILE_DIR/heap.prof" http://127.0.0.1:64893/debug/pprof/heap

# Goroutines
curl -q -LSsf -H "Authorization: Bearer ${SERVER_TOKEN}" 'http://127.0.0.1:64893/debug/pprof/goroutine?debug=2'
```

Run Go tools in the Docker toolchain container. To inspect a saved CPU profile,
mount the exact profile directory read-only and remove that run directory when
the investigation is complete:

```bash
PROJECT_TMP_DIR="${TMPDIR:-${HOME}/.local/tmp}/apimgr/vidveil"
GO_CACHE="${GO_CACHE:-${PROJECT_TMP_DIR}/go/mod}"
GO_BUILD="${GO_BUILD:-${PROJECT_TMP_DIR}/go/build}"
mkdir -p "$GO_CACHE" "$GO_BUILD"
timeout -k 30 3600 docker run --rm --no-healthcheck \
  --name "vidveil-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')" \
  --memory=4g --cpus=2 --cpu-shares=256 \
  -v "$PROFILE_DIR:$PROFILE_DIR:ro" \
  -w "$PROFILE_DIR" -e GOMODCACHE="$GO_CACHE" \
  -e GOCACHE="$GO_BUILD" casjaysdev/go:latest go tool pprof -top cpu.prof
```

---

## Getting Help

If you can't resolve an issue:

1. **Check existing issues:**
   - [GitHub Issues](https://github.com/apimgr/vidveil/issues)

2. **Gather information:**
   ```bash
   # Version
   vidveil --version

   # System info
   vidveil --status

   # Relevant logs
   tail -100 ~/.local/log/apimgr/vidveil/error.log
   ```

3. **Open new issue:**
   - Include version, OS, and steps to reproduce
   - Attach relevant logs (remove sensitive info)

#!/usr/bin/env bash
# Manual PART 10 checks with disposable local databases and no managed credentials.
set -euo pipefail

project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
if ! command -v docker >/dev/null 2>&1; then
  printf 'Docker is required to run database compatibility checks.\n' >&2
  exit 69
fi

project_tmp_dir=${PROJECT_TMP_DIR:-${TMPDIR:-$HOME/.local/tmp}/apimgr/vidveil}
mkdir -p "$project_tmp_dir/go/mod" "$project_tmp_dir/go/build" "$project_tmp_dir/runs"
run_dir=$(mktemp -d "$project_tmp_dir/runs/vidveil-database-compat-XXXXXX")
chmod 0700 "$run_dir"

new_suffix() {
  od -An -N4 -tx1 /dev/urandom | tr -d ' \n'
}

container_ipv4() {
  docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"
}

network_name="vidveil-$(new_suffix)"
libsql_container="vidveil-$(new_suffix)"
postgres_container="vidveil-$(new_suffix)"
mysql_container="vidveil-$(new_suffix)"
mariadb_container="vidveil-$(new_suffix)"
mssql_container="vidveil-$(new_suffix)"
runner_container="vidveil-$(new_suffix)"
mssql_password="$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')Aa1!"

# shellcheck disable=SC2329
# cleanup is invoked by the EXIT, INT, and TERM traps below.
cleanup() {
  cleanup_status=$?
  trap - EXIT INT TERM
  for container_name in "$runner_container" "$mssql_container" "$mariadb_container" "$mysql_container" "$postgres_container" "$libsql_container"; do
    docker rm -f "$container_name" >/dev/null 2>&1 || true
  done
  docker network rm "$network_name" >/dev/null 2>&1 || true
  if [[ -d "$run_dir" ]]; then
    rm -r -- "$run_dir"
  fi
  return "$cleanup_status"
}
trap cleanup EXIT INT TERM

docker network create --label owner=vidveil "$network_name" >/dev/null
docker run --rm -d --no-healthcheck --name "$libsql_container" --network "$network_name" \
  --memory=1g --cpus=1 --cpu-shares=256 -e SQLD_HTTP_LISTEN_ADDR=0.0.0.0:8080 \
  ghcr.io/tursodatabase/libsql-server:latest >/dev/null
docker run --rm -d --no-healthcheck --name "$postgres_container" --network "$network_name" \
  --memory=1g --cpus=1 --cpu-shares=256 -e POSTGRES_DB=vidveil \
  -e POSTGRES_USER=postgres -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17-alpine >/dev/null
docker run --rm -d --no-healthcheck --name "$mysql_container" --network "$network_name" \
  --memory=1g --cpus=1 --cpu-shares=256 -e MYSQL_DATABASE=vidveil \
  -e MYSQL_ALLOW_EMPTY_PASSWORD=yes mysql:8.4 >/dev/null
docker run --rm -d --no-healthcheck --name "$mariadb_container" --network "$network_name" \
  --memory=1g --cpus=1 --cpu-shares=256 -e MARIADB_DATABASE=vidveil \
  -e MARIADB_ALLOW_EMPTY_ROOT_PASSWORD=1 mariadb:11.4 >/dev/null
docker run --rm -d --no-healthcheck --name "$mssql_container" --network "$network_name" \
  --memory=4g --cpus=2 --cpu-shares=256 -e ACCEPT_EULA=Y -e MSSQL_PID=Developer \
  -e "MSSQL_SA_PASSWORD=$mssql_password" mcr.microsoft.com/mssql/server:2022-latest >/dev/null

compat_libsql_url="http://$(container_ipv4 "$libsql_container"):8080"
compat_postgres_url="postgres://postgres@$(container_ipv4 "$postgres_container"):5432/vidveil?sslmode=disable"
compat_mysql_url="mysql://root@$(container_ipv4 "$mysql_container"):3306/vidveil"
compat_mariadb_url="mysql://root@$(container_ipv4 "$mariadb_container"):3306/vidveil"
compat_mssql_url="sqlserver://sa:${mssql_password}@$(container_ipv4 "$mssql_container"):1433?database=master&encrypt=disable"

timeout -k 30 1800 docker run --rm --no-healthcheck --name "$runner_container" \
  --network "$network_name" --memory=6g --cpus=2 --cpu-shares=256 \
  --user "$(id -u):$(id -g)" \
  -v "$project_dir:/app" -v "$project_tmp_dir:$project_tmp_dir" -w /app \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e VIDVEIL_DATABASE_COMPATIBILITY=1 \
  -e "VIDVEIL_COMPAT_LIBSQL_URL=$compat_libsql_url" \
  -e "VIDVEIL_COMPAT_POSTGRES_URL=$compat_postgres_url" \
  -e "VIDVEIL_COMPAT_MYSQL_URL=$compat_mysql_url" \
  -e "VIDVEIL_COMPAT_MARIADB_URL=$compat_mariadb_url" \
  -e "VIDVEIL_COMPAT_MSSQL_URL=$compat_mssql_url" \
  -e GOMODCACHE="$project_tmp_dir/go/mod" -e GOCACHE="$project_tmp_dir/go/build" \
  -e TMPDIR="$run_dir" casjaysdev/go:latest \
  go test ./src/server/service/database -run '^TestDatabaseCompatibility$' -count=1

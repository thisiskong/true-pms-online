#!/usr/bin/env bash
# tsdb service benchmark over HTTP, on the dev ClickHouse from deployment/infra.
#
# Each run gets a fresh database (tsdb_bench) and a fresh service container (cold series cache), then
# posts 20.16 M lines. The service runs as its production image on the compose network; the client
# (bench/httpbench) runs there too, so no Docker port forwarding sits in the path.
#
# Usage (from service/tsdb, deployment/infra up, its .env readable):  bash bench/run.sh [OUT_DIR]
# Needs: docker, go. Takes about 5 minutes. Results: OUT_DIR/results.jsonl and OUT_DIR/report.md.
# To compare with another build (e.g. before a change), start both and run `httpbench compare`.
set -euo pipefail

HERE="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${1:-$HERE/bench/out}"
INFRA_ENV="$HERE/../../deployment/infra/.env"
NET=pms-infra_default
DB=tsdb_bench
SVC=tsdb-bench-svc
LABEL="${LABEL:-tsdb}"
mkdir -p "$OUT"
# Docker volume source: Windows form (C:/...) under Git Bash, unchanged elsewhere.
VOL="$(cygpath -m "$OUT" 2>/dev/null || echo "$OUT")"
: > "$OUT/results.jsonl"

CH_USER="$(grep -E '^CH_USER=' "$INFRA_ENV" | cut -d= -f2-)"
CH_PASSWORD="$(grep -E '^CH_PASSWORD=' "$INFRA_ENV" | cut -d= -f2-)"

echo "building the image and the bench client..."
docker build -q -t pms/tsdb:bench "$HERE" >/dev/null
(cd "$HERE" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$OUT/httpbench" ./bench/httpbench)

# MSYS_NO_PATHCONV: keep /var/run/docker.sock and /out as container paths under Git Bash on Windows.
bench() {
  MSYS_NO_PATHCONV=1 docker run --rm --network "$NET" \
    -v "$VOL:/out" -v /var/run/docker.sock:/var/run/docker.sock \
    -e CH_NATIVE_URL=clickhouse://clickhouse:9000 -e CH_USER="$CH_USER" -e CH_PASSWORD="$CH_PASSWORD" \
    gcr.io/distroless/static-debian12 /out/httpbench "$@"
}

start_svc() {
  docker rm -f $SVC >/dev/null 2>&1 || true
  # a whole day in one body, big queries allowed
  docker run -d --name $SVC --network "$NET" -e CH_NATIVE_URL=clickhouse://clickhouse:9000 \
    -e CH_USER="$CH_USER" -e CH_PASSWORD="$CH_PASSWORD" -e CH_DATABASE=$DB \
    -e TSDB_MAX_BODY=8589934592 -e TSDB_QUERY_TIMEOUT_S=600 -e TSDB_MAX_POINTS=50000000 \
    -e TSDB_SERIES_CACHE=2000000 pms/tsdb:bench >/dev/null
  for _ in $(seq 60); do
    [ "$(docker inspect -f '{{.State.Health.Status}}' $SVC)" = healthy ] && return 0
    sleep 1
  done
  docker logs $SVC; return 1
}

echo "=== one request with the whole day"
bench reset -db $DB
start_svc
bench ingest -url http://$SVC:8080 -mode stream -label "$LABEL" -containers $SVC,clickhouse -out /out/results.jsonl
bench settle -db $DB -label "$LABEL" -out /out/results.jsonl
bench queries -url http://$SVC:8080 -label "$LABEL" -out /out/results.jsonl

echo "=== 288 cycle files, 8 concurrent"
bench reset -db $DB
start_svc
bench ingest -url http://$SVC:8080 -mode cycles -c 8 -label "$LABEL" -containers $SVC,clickhouse -out /out/results.jsonl
docker rm -f $SVC >/dev/null

bench reset -db $DB -drop
MSYS_NO_PATHCONV=1 docker run --rm -v "$VOL:/out" gcr.io/distroless/static-debian12 \
  /out/httpbench report /out/results.jsonl | tee "$OUT/report.md"

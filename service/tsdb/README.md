# tsdb

Time-series metrics service: OpenTSDB-style ingest and query API on ClickHouse, or read-only in front of an existing OpenTSDB (`TSDB_BACKEND`). Design: [DESIGN.md](DESIGN.md).

Written in Go: one static binary, ClickHouse over its native protocol. [BENCHMARK.md](BENCHMARK.md) has throughput and query figures.

## Run (local dev)

Needs the ClickHouse from `deployment/infra` (`docker compose up -d` there; it also runs this service as container `tsdb` on port 8080, so stop that one first if you run it from source on the same port).

```powershell
cd service/tsdb
copy .env.example .env          # set CH_USER / CH_PASSWORD (same as deployment/infra/.env)
go run ./cmd/tsdb migrate       # creates database tsdb (idempotent)
go run ./cmd/tsdb               # serves on :8080 (TSDB_LISTEN or --listen :8081)
go build -o tsdb.exe ./cmd/tsdb # or build once
```

Settings come from the environment and `.env` (the environment wins); see `.env.example` and DESIGN.md "Configuration". `CH_NATIVE_URL` defaults to `clickhouse://localhost:19000`, the dev compose port. One process uses every core; there is no worker setting.

Image: `docker build -t pms/tsdb:dev .` (distroless, about 23 MB). The binary's subcommands are `serve` (default), `migrate [--database NAME]` and `healthcheck` (used by the image's HEALTHCHECK).

### Reading an existing OpenTSDB (`TSDB_BACKEND=opentsdb`)

The service can stand in front of an OpenTSDB instead of storing data itself: same API, read-only.

```powershell
$env:TSDB_BACKEND = "opentsdb"; $env:OPENTSDB_URL = "http://tyb-pms-etl-dn12.pms:4242"
go run ./cmd/tsdb --listen :8081
```

- Queries go to OpenTSDB one sub-query at a time, so an unknown metric or tag value gives an empty result for that sub-query, `query.index` matches the request, and `NaN` becomes `null`. The `tags` map is sent as group-by filters, because OpenTSDB ignores `tags` when `filters` is present.
- `/api/suggest` is forwarded. `metric=` / `tagk=` narrowing is ignored, since OpenTSDB cannot do it.
- `/api/health` checks OpenTSDB's `/api/version`.
- `/api/stats` lists metric names and the server's tag keys. Without meta tracking on the OpenTSDB side (`tsd.core.meta.enable_tsuid_tracking`), there are no per-metric series counts or last points, and OpenTSDB has no storage figures: those fields are `null`. Cached for 5 minutes.
- `/api/ingest` answers 501: write to OpenTSDB directly.

## Ingest

```bash
# raw body (plain or gzip)
curl -X POST localhost:8080/api/ingest -H 'Content-Type: text/plain' --data-binary @traffic5m.tsdb
curl -X POST localhost:8080/api/ingest --data-binary @traffic5m.tsdb.gz

# file upload (plain or .gz)
curl -X POST localhost:8080/api/ingest -F file=@traffic5m.tsdb.gz
```

Line format: `<metric> <timestamp s|ms> <value> <tagk=tagv> ...`. Response: `{"success": n, "failed": m, "errors": [...]}`, 200 when every line was stored, 400 when some lines were rejected (valid lines are still stored). Re-sending a file is harmless.

## Query

```bash
# POST (JSON body as in OpenTSDB)
curl -X POST localhost:8080/api/query -H 'Content-Type: application/json' -d '{
  "start": "1d-ago",
  "queries": [{ "metric": "in_bw", "aggregator": "sum", "downsample": "5m-avg-nan",
                "tags": { "ip": "10.163.193.127", "intf": "2" }, "explicitTags": true }]}'

# GET (OpenTSDB URL syntax; -g stops curl from interpreting the braces)
curl -g 'localhost:8080/api/query?start=1d-ago&end=now&m=avg:1h-max-nan:explicit_tags:in_bw{ip=10.163.193.127,intf=2}'
```

Also: `GET /api/health`, `GET /api/suggest?type=metrics|tagk|tagv&q=…`, `GET /api/stats`.

## Frontend

The main app has a **Metrics** page (`/metrics`): overview, metric list and a query explorer with charts. The explorer can chart up to 10 metrics at once, either on one chart with an optional right-hand axis or as split charts with linked zoom. It sends them as one `POST /api/query` with `showQuery` and uses `query.index` to tell results apart. In dev, Vite proxies `/tsdb/*` to this service on `http://localhost:8080`, so start it on that port.

## Tests

```bash
go test ./...
```

The end-to-end tests (`internal/api`) create and drop their own ClickHouse database, `tsdb_test`; `tsdb` is not touched. They are skipped when ClickHouse is unreachable. `internal/ingest` checks series ids against `testdata/series_ids.tsv`: ids are the keys of stored data and must never change.

## Benchmark

`bash bench/run.sh` (Git Bash or Linux, with `deployment/infra` up) runs the image against a fresh database, posts 20 M lines twice (one request; 288 requests 8 at a time), runs a query suite and reports throughput, CPU, memory and latency in `bench/out/report.md`. It takes about 5 minutes. Results: [BENCHMARK.md](BENCHMARK.md).

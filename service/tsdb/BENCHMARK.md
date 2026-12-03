# Benchmarks

The service is Go only. `bash bench/run.sh` measures the current build (ingest, storage, queries); the two runs below are the records of design decisions.

1. [Python vs Go service](#python-vs-go-service-2026-12-03) (2026-12-03): why the service is written in Go. The Go figures there are the current baseline.
2. [ClickHouse vs Postgres backend](#clickhouse-vs-postgres-backend-2026-11-27-backend-removed) (2026-11-27): why the Postgres backend was removed.

# Python vs Go service (2026-12-03)

**Outcome: Go was kept and the Python implementation was removed on 2026-12-03.** Run with `bench/run.sh` as it was then (it ran both images; it now runs only the Go image). Raw numbers: `bench/results-2026-12-03-http.jsonl`.

## Setup

| | |
|---|---|
| Dataset | Same as below: 250 devices × 40 interfaces × 7 metrics, 5-minute points for one UTC day = **20.16 M lines, 70 000 series**, generated in memory by the client. |
| Services | The production images, each as a fresh container with an empty database (`tsdb_bench`, re-created for every run) and a cold series cache. **Go**: `go.Dockerfile`, one process, ClickHouse native protocol. **Python**: `Dockerfile`, uvicorn with `TSDB_WORKERS` = 1 or 8, ClickHouse HTTP. Same settings otherwise (batches of 200 k rows). |
| Client | `httpbench` in a container on the compose network, so no port forwarding is in the path. Plain HTTP, `?details=false`. |
| Ingest modes | **1 request**: the whole day in one streamed body (a bulk backfill). **288 requests, 8 concurrent**: one body per 5-minute cycle (70 000 lines), 8 in flight (pollers). Each mode starts from an empty database. |
| Measured | Wall time until every response is in (all lines stored, checked); CPU seconds and peak memory (working set, without page cache) of the service and ClickHouse containers, from the Docker API. Then one already-stored cycle is sent again (a poller retry). |
| Queries | After the 1-request ingest and `OPTIMIZE FINAL`: the suite from the run below, first run plus 15 warm runs (median / p95), and 32 single-series queries at once. |
| Machine | Dev laptop, Intel Core Ultra 5 225H (14 cores), Windows 11, Docker Desktop (14 CPUs, 16 GB). Client, service and ClickHouse 26.8.36.3 share it. |

## Ingest

| Service | Mode | Seconds | Lines/s | Service CPU-s | Lines per CPU-s | Service peak memory | ClickHouse CPU-s | Re-send 1 cycle |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| **Go** | 1 request | 13.1 | **1 543 k** | 7.5 | 2 688 k | 163 MB | 13.0 | 0.11 s |
| Python, 1 worker | 1 request | 50.2 | 402 k | 45.0 | 448 k | 1 852 MB | 18.8 | 0.42 s |
| Python, 8 workers | 1 request | 48.7 | 414 k | 44.3 | 455 k | 2 286 MB | 16.2 | 0.38 s |
| **Go** | 288 requests, 8 concurrent | 9.0 | **2 237 k** | 18.4 | 1 096 k | 794 MB | 14.0 | 0.26 s |
| Python, 1 worker | 288 requests, 8 concurrent | 59.1 | 341 k | 59.9 | 337 k | 449 MB | 20.8 | 0.21 s |
| Python, 8 workers | 288 requests, 8 concurrent | 17.3 | 1 168 k | 73.4 | 275 k | 840 MB | 18.4 | 0.19 s |

- **One request (backfill): Go is 3.8× faster and uses 6× less CPU and 11× less memory.** One request is served by one Python worker process, so 8 workers do not help; Go parses on one goroutine while the previous batch is being inserted.
- **Concurrent pollers: Go is 1.9× faster than Python with 8 workers, on 4× less CPU.** Go is still far from busy here (18.4 CPU-s in 9 s ≈ 2 cores); the 8 concurrent requests and ClickHouse insert latency set the pace. Python with 8 workers keeps about 8 cores busy.
- **ClickHouse works less for Go** (13–14 CPU-s against 16–21 for the same rows): native-protocol columnar blocks need no parsing of an HTTP row format.
- In production terms: one 7 M-line `traffic5m` cycle takes about 3–5 s on one Go process (3–6 CPU-s); Python needs about 6–20 s and 15–25 CPU-s.

## Storage after OPTIMIZE FINAL

| Written by | Rows | Disk | Bytes/point |
|---|---:|---:|---:|
| Go | 20 160 000 | 91.3 MB | 4.75 |
| Python, 1 worker | 20 160 000 | 95.1 MB | 4.95 |
| Python, 8 workers | 20 160 000 | 94.7 MB | 4.93 |

Same schema, same rows; the 4 % difference is ClickHouse's compression of the parts each run produced, not a difference in the data.

## Queries

Median / p95 in ms over 15 warm runs. ClickHouse does the heavy work, so the services are close; Go saves the HTTP overhead per ClickHouse round trip and is faster where the service itself builds large responses.

| Query | Result | Go | Python, 1 worker | Python, 8 workers |
|---|---|---:|---:|---:|
| 1 series, raw (288 pts) | 1 × 288 | **12.8** / 13.9 | 14.7 / 15.9 | 15.6 / 17.6 |
| 1 series, 1h-avg | 1 × 24 | **12.5** / 13.1 | 15.7 / 19.5 | 15.9 / 28.4 |
| 1 device, 40 series grouped, 5m-sum | 40 × 288 | **27.1** / 33.0 | 29.7 / 38.5 | 29.1 / 39.8 |
| 1 device total (40 summed), 1h-sum | 1 × 24 | **19.0** / 23.5 | 24.1 / 27.3 | 21.1 / 23.9 |
| 1 device, p95 per intf, 1h | 40 × 24 | **22.0** / 22.8 | 25.4 / 27.6 | 23.2 / 25.3 |
| 1 device, fill zero (service-side agg), 5m-avg | 40 × 288 | **23.7** / 24.6 | 30.5 / 32.6 | 30.4 / 34.0 |
| 10 devices regexp, per device, 1h-max | 10 × 24 | **39.9** / 50.1 | 42.8 / 46.0 | 41.4 / 48.1 |
| whole metric total (10k series), 1h-sum | 1 × 24 | **114.7** / 129.5 | 131.8 / 161.8 | 127.2 / 170.0 |
| whole metric, every series (none), 1d-avg | 10000 × 1 | **111.4** / 123.1 | 171.8 / 188.1 | 173.0 / 186.7 |
| whole metric total, raw 5m (no downsample) | 1 × 288 | **103.3** / 111.0 | 119.1 / 145.9 | 117.1 / 153.1 |
| 32 single-series queries at once (wall time) | | **99.6** | 152.8 | 102.5 |

**Same answers.** A parity check ran both services on one database written by one ingest, and `httpbench compare` checked every query. Groups, tags and timestamps were identical; values were identical or within 4 × 10⁻¹⁵ relative, which is floating-point summation order in ClickHouse's parallel aggregation (two runs of the Python service differ from each other the same way).

## Reading the results

- **Ingest is where the implementations differ:** 2–4× the throughput, 4–6× less CPU per line, and with one request also about 11× less memory. Go reaches with one process what Python needs 8 worker processes for, and a bulk backfill in one request is not limited to one core's parsing speed.
- **Queries are 5–25 % faster in Go** (up to 1.5× when the service builds a 10 000-series response); both are fast enough for dashboards.
- **Both are drop-in compatible:** same API, responses, settings and schema (see DESIGN.md, "Two implementations"). Either can be switched for the other without changing pollers, the backend or the database.
- Python's advantages are outside these numbers: the rest of the team's services and tooling are Python, and there is one less language to maintain.

# ClickHouse vs Postgres backend (2026-11-27, backend removed)

**The Postgres backend was removed on 2026-12-03** because of the storage and wide-scan results below; this section stays as the record of why. Run with `bench/backends.py`, an in-process Python benchmark removed with the Python service. Raw numbers are in `bench/results-2026-11-27.json`.

## Setup (Postgres comparison)

| | |
|---|---|
| Dataset | 250 devices × 40 interfaces × 7 metrics (`in_octets` … `in_err`), 5-minute points for one UTC day (288 cycles) = **20.16 M points, 70 000 series**. Deterministic and identical for both backends. |
| Ingest path | The real pipeline (`ingest_stream`: parse, series ids, batches of 200 k), one stream, **one worker process**. |
| Query path | `run_query`, the same code that serves `POST /api/query`. Each query runs once (first), then 15 times (median / p95). |
| Machine | Dev laptop, Windows 11, 14 cores, 15 GB RAM. The service runs on the host; the databases run in Docker from `deployment/infra`. |
| ClickHouse | 26.8.36.3, default settings. Sizes were measured after `OPTIMIZE TABLE … FINAL`. |
| Postgres | 18.6, **default settings** (`shared_buffers` 128 MB, `work_mem` 4 MB, 2 parallel workers). `VACUUM ANALYZE` ran after ingest. |

## Ingest and storage (Postgres comparison)

| | ClickHouse | Postgres | Ratio |
|---|---:|---:|---:|
| Ingest, 20.16 M lines | 135 s | 339 s | |
| **Lines per second (1 worker)** | **149 k** | **60 k** | CH 2.5× faster |
| Re-send one cycle (70 k existing points) | 1.7 s | 3.2 s | |
| Points table on disk | 101 MB | 2 072 MB (1 214 MB heap + PK index) | |
| **Bytes per point** | **5.0** | **102.8** | PG 21× larger |
| All tables | 105 MB | 2 110 MB | |

ClickHouse compresses 665 MB of raw columns to 101 MB (6.6×). Postgres stores each point as a roughly 56-byte heap tuple plus a primary-key index entry.

## Queries (one day, `in_bw`, Postgres comparison)

Times in ms. Lower is better. ClickHouse has a floor of about 35 ms per query here, because each sub-query is two HTTP round trips (resolve, then points). Postgres uses pooled binary connections.

| Query | Result | CH median | CH p95 | PG median | PG p95 | Faster |
|---|---|---:|---:|---:|---:|---|
| 1 series, raw | 288 pts | 37 | 48 | **8** | 9 | PG 4.7× |
| 1 series, `1h-avg` | 24 pts | 39 | 41 | **9** | 11 | PG 4.5× |
| 1 device, 40 series grouped, `5m-sum` | 40 × 288 | 73 | 79 | **57** | 67 | PG 1.3× |
| 1 device total (40 summed), `1h-sum` | 24 pts | 51 | 55 | **24** | 27 | PG 2.1× |
| 1 device, `1h-p95` per intf | 40 × 24 | 57 | 62 | **36** | 39 | PG 1.6× |
| 1 device, `5m-avg-zero` (Python aggregation) | 40 × 288 | 78 | 83 | **61** | 75 | PG 1.3× |
| 10 devices via regexp filter, `1h-max` | 10 × 24 | **89** | 97 | 355 | 378 | CH 4.0× |
| Whole metric total (10 000 series), `1h-sum` | 24 pts | **281** | 321 | 3 864 | 3 904 | CH 13.7× |
| Whole metric, every series (`none`), `1d-avg` | 10 000 × 1 | **363** | 392 | 3 827 | 3 960 | CH 10.5× |
| Whole metric total, raw 5 m | 288 pts | **261** | 291 | 4 533 | 4 636 | CH 17.4× |
| 32 single-series queries at once (wall) | | **378** | | 2 173 | | CH 5.7× |
| `/api/suggest` tagv | 25 values | 11 | | **5** | | PG 2.3× |

The 32-at-once Postgres figure was measured once, at the start of a burst. It probably includes opening up to 9 new pool connections (`min_size` is 1). Treat it as an upper bound.

**Same answers.** Every query returned the same groups, keys and number of points on both backends. Values match to 3 decimals everywhere. Where they differ beyond that, it is floating-point summation order: sums over 10 000 series with values around 10⁷. `p95` matched too, although ClickHouse's `quantile` is approximate in general and Postgres's `percentile_cont` is exact.

## Reading the results (Postgres comparison)

- **Small dashboard queries (one series or one device) are faster on Postgres**, because it has no per-query HTTP overhead and finds the points through the primary-key index. Both backends answer these in well under 100 ms, so users won't notice the difference.
- **Wide scans are 10–17× slower on Postgres.** That covers a whole metric, many devices, or a regexp over the tag index. Postgres reads row by row from about 100-byte tuples, while ClickHouse reads a few compressed columns in parallel. This gap grows with the data. At 10× the series count, Postgres would need around 40 s for a whole-metric query and hit the 30 s query timeout.
- **Postgres ingest is about 2.5× slower per worker and storage is about 21× larger.** At the full `traffic5m` scale in DESIGN.md (about 2 B points per day), Postgres would need about 200 GB of disk per day, against about 10 GB on ClickHouse. Ingest itself keeps up on either backend: one 7 M-point cycle takes about 2 min on one Postgres worker, against about 47 s on ClickHouse. Storage and wide queries are the limits.

## Recommendation at the time

| Use case | Backend |
|---|---|
| Full-scale traffic5m (about 1 M interfaces, billions of points per day), metric-wide dashboards | **ClickHouse** |
| Small or medium installs: up to roughly 10–50 M points per day and tens of thousands of series per metric, mostly per-device dashboards, where running ClickHouse is not wanted | **Postgres** |

Easy wins for Postgres before reaching for ClickHouse: raise `shared_buffers` (25 % of RAM) and `work_mem` (for example 64 MB), which this run left at their defaults; set `PG_POOL_SIZE` to the expected concurrency; and add downsampled rollup tables (Roadmap phase 3) for metric-wide views.

## Found along the way

The ClickHouse backend could not serve a query matching more than a few thousand series. The series ids were sent as one HTTP form field, which ClickHouse caps at 128 KB (`http_max_field_value_size`, read from the server profile, so it cannot be raised per query). The ids now go as an external table `_sel` (`query/plan.py`), and `test_many_series_in_one_query` covers it on both backends.

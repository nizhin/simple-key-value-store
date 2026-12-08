# Leaderboard results log

Every change is measured 3 times. Columns: change → throughput → average latency → error rate.
Numbers from this machine are only relative; the professor's hardware decides the real ones.

**Machine (unless noted):** Apple M1 Pro (6 performance + 2 efficiency cores), 16 GB RAM, macOS 27.2.
Client and all servers on the same machine, over loopback.

---

## Phase 0: Baseline (2026-12-07)

**Servers:** the CA3 submission (commit `b377107`), run natively (no Docker): 3 SQLite nodes on
`127.0.0.1:8081–8083` behind the HTTP router on `:8080` (consistent hashing, 150 virtual nodes),
`LOG_REQUESTS=false`, fresh data files. Every SET is written to SQLite with
`synchronous(EXTRA)`.

**Client:** 3 threads, Python 3.13 + `requests` 2.34.

| Row | Script | Ops (real) | Throughput reported (ops/s) | Avg latency reported | Errors | Notes |
|---|---|---|---|---|---|---|
| B0 | `baseline/benchmark_original.py`, unchanged | 300 | 3,308 / 3,563 / 3,695 | 2.02 / 1.72 / 1.64 ms | **150 of 300 (50%)**, not reported | Counts 600 ops (double); all GETs are 404s |
| B1 | `baseline/benchmark_fixed.py`, 100 ops/thread | 300 | 1,802 / 1,770 / 1,836 | 1.66 / 1.69 / 1.62 ms | 0% | New TCP connection per request |
| B1 | same, 1,000 ops/thread | 3,000 | 1,685 / 1,786 / 1,874 | 1.78 / 1.68 / 1.60 ms | 0% | |
| B2 | `benchmark_fixed.py --session`, 100 ops/thread | 300 | 2,259 / 2,282 / 2,283 | 1.32 / 1.31 / 1.31 ms | 0% | Persistent connection per thread |
| B2 | same, 1,000 ops/thread | 3,000 | 2,362 / 2,444 / 2,358 | 1.27 / 1.23 / 1.27 ms | 0% | |

**Takeaways**

- The original script's reported throughput is about **2× the truth**: it divides 600 by the time
  while only 300 requests are sent, and half of those fail. The honest number for the original
  design is ~1,800 ops/s.
- Persistent connections save ~0.4 ms per request (+30% throughput).
- Even with persistent connections, each request still takes ~1.25 ms. That's HTTP + `requests` +
  the router hop + SQLite. Our target per-request time is tens of µs.
- Little's law checks out: 3 in flight ÷ 1.27 ms ≈ 2,360 ops/s, matching the measured value.

**Reproduce:** build the CA3 server from commit `b377107`, start 3 nodes with
`LISTEN_ADDR=127.0.0.1:808N DATA_FILE=... LOG_REQUESTS=false` and the router with
`ROLE=router LISTEN_ADDR=127.0.0.1:8080 NODES=127.0.0.1:8081,127.0.0.1:8082,127.0.0.1:8083`,
then run the scripts in `baseline/` (they need `pip install requests`).

---

## Phase 1: Go server microbenchmarks (2026-12-07)

`go test -bench . -benchmem ./server`, no network. This is the server's CPU cost per request,
excluding system calls.

| Benchmark | Time per op | Allocations per op |
|---|---|---|
| Full GET path (decode → store → encode → flush) | 41 ns | **0** |
| Full SET path | 83 ns | 2 (copy of key and value; unavoidable for a new key) |
| Store GET alone | 17 ns | 0 |
| Store SET alone | 42 ns | 2 |

- The server's own work is ~0.04–0.08 µs per request. The network round trip (system calls,
  waking the goroutine) will cost microseconds, so **the store is not the bottleneck**.
- Parallel store GETs only scale ~2× on 8 cores. Even a read lock writes to shared memory (the
  reader count), so each shard's lock moves between cores. That's tens of ns, far below the
  network cost; revisit only if profiling shows it.
- (A first version of the parallel benchmark had every goroutine walk the keys in the same order,
  so they all hit the same shard at once. Fixed by giving each goroutine its own starting point.)

**Smoke test:** a naive Python client (`struct` + 3 `recv` calls per GET) over loopback on
one connection: **~37 µs per round trip** (≈27k ops/s from one connection), versus 1.25 ms for the
baseline.

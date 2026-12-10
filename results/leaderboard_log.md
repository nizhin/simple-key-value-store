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
then run the scripts (they need `pip install requests`). `baseline/benchmark_fixed.py` (rows B1, B2)
was later removed from the submission; it remains in git history: `git show baa4623:baseline/benchmark_fixed.py`.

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

---

## Phase 2: Go client, first runs on the Mac (2026-12-08)

**Setup:** `bin/kvserver` × 3 on `127.0.0.1:7001–7003` + `bin/kvbench`, all on the M1 Pro over loopback.
SET phase then GET phase (every value checked), values `value_<i>`. Single runs (sweep), so
treat ±5% as noise.

| Conns | Throughput (ops/s, both phases) | Avg latency | p99 | Errors |
|---|---|---|---|---|
| 1 | 26,027 | 0.038 ms | 0.076 ms | 0 |
| 3 | **39,483** | **0.076 ms** | 0.140 ms | 0 |
| 8 | 57,357 | 0.139 ms | 0.260 ms | 0 |
| 16 | 62,754 | 0.254 ms | 0.646 ms | 0 |
| 32 | 68,111 | 0.469 ms | 0.645 ms | 0 |
| 64 | 64,560 | 0.989 ms | 2.084 ms | 0 |
| 128 | 64,598 | 1.977 ms | 4.872 ms | 0 |

Long run at 32 conns (2M requests per phase): **65,542 ops/s, 0.488 ms avg, 0 errors in 4M requests.**

**Where the time goes (during the 32-conn run):** the whole machine is 97% busy, **66% of it in
the kernel** (`top`: 31% user, 66% sys). Our processes use only ~4.5 of the 8 cores (client ~1.5–1.8,
each server ~0.7–0.95); the rest is macOS loopback networking. So on one Mac the OS network stack
is the ceiling, at ~65k ops/s from ~16 connections on. Adding connections past that only adds
latency (Little's law: 128 conns ÷ 65k ops/s ≈ 2 ms). This says nothing about the
multi-machine setup, where each machine has 64 cores and the client and nodes don't share a kernel.

**Comparison with last year:** with the same 3 connections, 39.5k ops/s at 0.076 ms, versus the
record of 36.2k at 0.08 ms. Not a fair comparison (loopback vs a real network), but the client
and server are clearly not the limit at low concurrency.

**Load split:** 29.6% / 35.4% / 35.0% across the three nodes. The ring's split depends on the node
addresses being hashed; this set of addresses lands ~5 points below a third on one node. Worth
checking whether more virtual nodes evens it out (only matters if one node saturates first).

---

## Phase 3: first multi-machine run on AWS (2026-12-08)

**Setup:** 4 × `c7i-flex.large` (2 vCPUs each; the largest type a Free-plan account may launch),
Amazon Linux 2023, us-east-2a, same subnet (flex types don't support cluster placement groups).
3 nodes + 1 separate client machine. `aws/leaderboard/` scripts (local only). Single sweep, 300k
requests per phase. CSV: `results/ec2/aws-separate-20261208-121316.csv`.

| Conns | Throughput (ops/s) | Avg latency | p99 | Errors |
|---|---|---|---|---|
| 1 | 8,054 | 0.124 ms | 0.368 ms | 0 |
| 3 | 25,033 | 0.119 ms | 0.323 ms | 0 |
| 8 | 59,284 | 0.134 ms | 0.355 ms | 0 |
| 16 | 109,808 | 0.144 ms | 0.347 ms | 0 |
| 32 | 188,915 | 0.168 ms | 0.420 ms | 0 |
| 64 | 288,725 | 0.218 ms | 0.537 ms | 0 |
| **128** | **329,352** | **0.381 ms** | 1.112 ms | 0 |
| 256 | 304,505 | 0.821 ms | 3.330 ms | 0 |
| 512 | 277,086 | 1.826 ms | 3.647 ms | 0 |

Repeat at 128 conns, 3M requests per phase: **307,242 ops/s, 0.414 ms avg, 0 errors in 6M requests.**

**Findings**

- **Real round trip ≈ 0.10–0.12 ms** per request on one connection (p50 0.10 ms). Throughput grows
  almost linearly with connections up to ~32–64 while latency barely moves: exactly the closed-loop
  model.
- **The knee on these machines is ~64–128 connections.** Past it, throughput drops and latency
  doubles with each doubling of connections.
- **Bottleneck = the 2-vCPU client machine.** During the 128-conn run (`mpstat`): client 92% busy
  (22% user, 48% sys, 23% softirq), kv1 52% busy. ~80% of the client's CPU is the Linux network
  stack, not our code: about **6 µs of client CPU per request**, matching the Phase 2 estimate.
- `ping` is misleading here (0.275 ms vs 0.10 ms real): with one ping every 0.2 s the idle CPUs go
  into deep sleep. Removed from the AWS script.
- Little's law holds: 128 ÷ 307k ops/s = 0.417 ms vs 0.414 ms measured.

**What this means for 64-core lab machines:** the client's work is spread over 64 cores instead
of 2, so the knee should move to many more connections and much higher throughput. How far
depends on how well the kernel's network processing spreads across cores and on the network
card's packet rate, which only a run on big machines will show.

---

## Phase 4: first lab run, epoll server (2026-12-10)

**Setup:** lab machines (AMD Ryzen 9 7950X, 16 cores / 32 threads, Ubuntu 22.04, 10 Gb/s Intel X540
with 32 queues). Nodes on `192.168.0.11`, `.14`, `.15` running `kvserver -epoll`; client on a
separate lab machine. Time-based client, 5 s per phase, values `value_<n>`. 7 sweeps, 3 runs per
connection count (12 at 832). CSVs: `results/machine_tests/`.

| Conns | Throughput (avg) | Run-to-run spread | Avg latency | p99 |
|---|---|---|---|---|
| 512 | 1,429,567 | 0.3% | 0.357 ms | 1.70 ms |
| 704 | 1,465,454 | 0.4% | 0.480 ms | 2.46 ms |
| 768 | 1,469,322 | 0.4% | 0.522 ms | 2.68 ms |
| 824 | 1,472,588 | 0.3% | 0.559 ms | 2.83 ms |
| 832 | 1,469,643 | 0.9% (12 runs) | 0.565 ms | 2.86 ms |
| 896 | 1,466,289 | 0.4% | 0.610 ms | 2.99 ms |
| 1024 | 1,463,813 | 0.7% | 0.699 ms | 3.19 ms |
| 1152 | 1,450,559 | 0.9% | 0.793 ms | 3.33 ms |
| 1280 | 1,426,743 | 0.6% | 0.896 ms | 3.35 ms |
| 1500 | 1,394,559 | 1.2% | 1.075 ms | 3.31 ms |
| 2048 | 1,301,529 | 2.4% | 1.572 ms | 3.05 ms |

**0 errors in ~1.1 billion requests.** SET and GET are equal (1.470M vs 1.469M at 832).

**Findings**

- **Peak ≈ 1.47M ops/s**, about 40× last year's record (36.2k). Throughput is flat (within 0.6%,
  i.e. within noise) from ~700 to 1,024 connections, then falls; latency rises linearly with
  connections (Little's law: 832 / 1.47M = 0.566 ms vs 0.565 ms measured).
- Candidate default: **768 connections** (1.469M, -0.2% from peak, 0.52 ms avg, 8% lower latency than 832).
- Not the network: at 1.47M ops/s the client sends and receives ~1.3 Gb/s each way (~13% of 10 Gb/s).
  The plateau then decline past 1,024 points to CPU saturation, most likely on the client, which
  handles every request (~3M packets/s); not yet confirmed with `top`.
- Missing: goroutine-server runs (to measure the epoll gain on real hardware), connection counts
  below 512 (incl. 3 conns for last year's comparison), and CPU readings.

**Decision (2026-12-10):** defaults set to **768 connections** (`kvbench -conns`) and the **epoll
server on Linux** (`kvserver`; `-epoll=false` for the goroutine server, which is also the automatic
fallback on non-Linux systems). Epoll measured marginally better than the goroutine server on the
lab machines (comparison runs not kept as CSV).

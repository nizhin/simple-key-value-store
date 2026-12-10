# KV Store Cluster (CSCI 5144 Leaderboard)

Team: Quenton Ni, Theo Nguyen, Sudeep Srisailapu, Tien Cao

A 3-node in-memory key-value store and a benchmark client, written in Go.
Measured on the lab machines: **~1.47 million operations/second, 0.52 ms average latency, 0% errors.**

## Run it

The `bin/` programs are ready to run on Linux x86-64 (like the lab machines). Nothing to install.

**1. Start a node on each of the 3 node machines:**

```sh
./bin/kvserver
```

It prints `ready [::]:7001 (epoll server)` and keeps running (Ctrl-C to stop).

**2. Run the benchmark on the client machine**, with the 3 nodes' addresses:

```sh
./bin/kvbench -nodes 192.168.0.11:7001,192.168.0.14:7001,192.168.0.15:7001
```

It runs for about 20 seconds (10 s of SETs, then 10 s of GETs) and prints:

- the **`TOTAL`** row: **throughput** (ops/s) and **average latency** (ms), plus p50/p99/p99.9
- **`Error rate`**: the percentage of failed requests

Use the machines' fast-network addresses (on the lab machines, `192.168.0.x` on the 10 Gb/s link).

### Options

| Option | Default | Meaning |
|---|---|---|
| `kvbench -conns N` | 768 | Connections in flight (each sends one request, waits for the reply, then sends the next) |
| `kvbench -duration D` | 10s | Length of each phase (SET, then GET) |
| `kvbench -value-size N` | 0 | Pad values to N bytes (0: `value_<n>`, as in the original script) |
| `kvserver -addr A` | `:7001` | Address to listen on |
| `kvserver -epoll=false` | epoll on | Use one goroutine per connection instead of epoll event loops |

### Everything on one machine

```sh
./bin/kvserver -addr 127.0.0.1:7001 &
./bin/kvserver -addr 127.0.0.1:7002 &
./bin/kvserver -addr 127.0.0.1:7003 &
./bin/kvbench          # defaults to these three local addresses
kill %1 %2 %3          # stop the nodes
```

### Build from source (any OS, Go 1.26+)

```sh
go build -o bin/ ./cmd/...
```

## Results

Lab machines (AMD Ryzen 9 7950X, 32 threads, 10 Gb/s), each node on its own machine, client on a fourth:

| Connections | Throughput | Avg latency | Errors |
|---|---|---|---|
| 512 | 1,429,567 ops/s | 0.357 ms | 0% |
| **768 (default)** | **1,469,322 ops/s** | **0.522 ms** | **0%** |
| 1024 | 1,463,813 ops/s | 0.699 ms | 0% |
| 2048 | 1,301,529 ops/s | 1.572 ms | 0% |

Throughput levels off around 700-1,000 connections while latency keeps rising, so 768 is the default.
For comparison, the original benchmark script (with its counting bugs fixed) against our previous
assignment's store (HTTP + SQLite) measured about 1,800 ops/s at 1.7 ms.

## How it works

- **Binary protocol over TCP** instead of HTTP + JSON. Every field is length-prefixed, so each side reads
  exactly the bytes it needs:
  - Request: `op (1 byte: 1=SET, 2=GET) | key length (2 bytes) | key | [SET only: value length (4 bytes) | value]`
  - Response: `status (1 byte: 0=OK, 1=NOT_FOUND, 2=ERROR) | [GET OK only: value length (4 bytes) | value]`
  - Integers are big-endian.
- **In-memory store** (no disk), split into 256 shards with one lock each, so requests rarely wait on each other.
- **Server:** on Linux, one epoll event loop per CPU thread handles all connections; elsewhere, one goroutine per connection.
- **Client-side consistent hashing** (150 virtual nodes per node): the client sends each request straight
  to the node that owns the key, with no router in between. Each node gets about a third of the keys.
- **Many connections, one request each.** Each connection sends a request and waits for its reply before
  sending the next one: no batching and no pipelining. Throughput comes from running many connections at once.
- **Every reply is checked.** The SET phase writes `key_<n> = value_<n>`; the GET phase reads the keys back
  and compares every value. Wrong values, missing keys and connection errors all count as errors.

## Changes from the original benchmark script

The provided `benchmark.py` is replaced by `kvbench`, which fixes these problems in it:

1. Throughput was counted twice (it divided twice the number of requests sent by the time).
2. Every GET asked for a key that was never set, so half the requests failed; failures were left out
   of the average latency and no error rate was reported.
3. It opened a new TCP connection for every request.
4. A monitoring thread removed latency samples, so the final average only covered the last few seconds.
5. 300 requests were too few to measure; `kvbench` runs for a fixed time instead.

## Credits

Design inspired by last year's top entry, L33t-KV (github.com/AureliusNguyen/L33t-KV): a binary protocol,
in-memory storage and client-side sharding. Ideas only; all code here is our own.

See `MANIFEST.txt` for a description of every file.

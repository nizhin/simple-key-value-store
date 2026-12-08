package bench

import (
	"net"
	"strings"
	"testing"
	"time"

	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/server"
	"simple-key-value-store/internal/store"
)

// startCluster runs n KV servers on free local ports for the duration of the
// test and returns their addresses and stores.
func startCluster(t *testing.T, n int) ([]string, []*store.Store) {
	t.Helper()
	var addrs []string
	var stores []*store.Store
	for range n {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		st := store.New(16)
		srv := server.New(st)
		go srv.Serve(ln)
		t.Cleanup(srv.Close)
		addrs = append(addrs, ln.Addr().String())
		stores = append(stores, st)
	}
	return addrs, stores
}

func testConfig(nodes []string) Config {
	return Config{Nodes: nodes, Conns: 8, Ops: 6000, Timeout: 30 * time.Second}
}

// A normal run: every request succeeds, every count adds up, and each node
// gets about a third of the keys.
func TestRunAgainstCluster(t *testing.T) {
	nodes, stores := startCluster(t, 3)
	cfg := testConfig(nodes)
	res, err := Run(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []Phase{res.Set, res.Get} {
		if p.Ops != cfg.Ops || p.Errors != 0 || len(p.Latencies) != cfg.Ops {
			t.Errorf("%s: ops %d, errors %d, latencies %d; want %d, 0, %d (first error: %s)",
				p.Name, p.Ops, p.Errors, len(p.Latencies), cfg.Ops, cfg.Ops, p.FirstError)
		}
		if p.Throughput() <= 0 || p.AvgLatency() <= 0 {
			t.Errorf("%s: throughput %.0f, avg latency %v; want both > 0", p.Name, p.Throughput(), p.AvgLatency())
		}
	}
	if res.Total.Ops != 2*cfg.Ops || res.Total.Elapsed != res.Set.Elapsed+res.Get.Elapsed {
		t.Errorf("TOTAL doesn't add up: ops %d, elapsed %v", res.Total.Ops, res.Total.Elapsed)
	}

	// The servers really hold the keys, split about evenly; the client's
	// per-node counts agree with what each server stored.
	total := 0
	for i, st := range stores {
		share := float64(st.Len()) / float64(cfg.Ops)
		if share < 0.25 || share > 0.42 {
			t.Errorf("node %d holds %.1f%% of the keys, want about a third", i, 100*share)
		}
		if res.Set.PerNode[i] != st.Len() {
			t.Errorf("node %d: client sent %d SETs, server holds %d keys", i, res.Set.PerNode[i], st.Len())
		}
		total += st.Len()
	}
	if total != cfg.Ops {
		t.Errorf("servers hold %d keys in total, want %d", total, cfg.Ops)
	}
}

// Ops that don't divide evenly across workers are still all sent, exactly once.
func TestRunUnevenSplit(t *testing.T) {
	nodes, _ := startCluster(t, 3)
	cfg := testConfig(nodes)
	cfg.Conns, cfg.Ops = 7, 1001
	res, err := Run(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Set.Ops != 1001 || res.Get.Ops != 1001 || res.Total.Errors != 0 {
		t.Errorf("SET ops %d, GET ops %d, errors %d; want 1001, 1001, 0", res.Set.Ops, res.Get.Ops, res.Total.Errors)
	}
}

// Values are padded to -value-size, and the servers store them in full.
func TestRunValueSize(t *testing.T) {
	nodes, stores := startCluster(t, 3)
	cfg := testConfig(nodes)
	cfg.ValueSize = 1000
	res, err := Run(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total.Errors != 0 {
		t.Fatalf("%d errors; first: %s", res.Total.Errors, res.Total.FirstError)
	}
	for _, st := range stores {
		if v, ok := st.Get([]byte("key_0")); ok {
			if len(v) != 1000 || !strings.HasPrefix(string(v), "value_0x") {
				t.Errorf("key_0 stored as %d bytes starting %.10q; want 1000 bytes starting \"value_0x\"", len(v), v)
			}
			return
		}
	}
	t.Error("no server holds key_0")
}

// GETs of keys that were never set must all count as errors, not be skipped
// (the original script's bug).
func TestGetOfMissingKeysCountsErrors(t *testing.T) {
	nodes, _ := startCluster(t, 3)
	cfg := testConfig(nodes)
	workers, err := newWorkers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)

	p := runPhase("GET", workers, protocol.OpGet, cfg) // no SET phase first
	if p.Ops != cfg.Ops || p.Errors != cfg.Ops || len(p.Latencies) != 0 || p.Throughput() != 0 {
		t.Errorf("ops %d, errors %d, latencies %d, throughput %.0f; want %d, %d, 0, 0",
			p.Ops, p.Errors, len(p.Latencies), p.Throughput(), cfg.Ops, cfg.Ops)
	}
	if !strings.Contains(p.FirstError, "unexpected status 1") {
		t.Errorf("first error %q, want it to mention NOT_FOUND (status 1)", p.FirstError)
	}
}

// A GET that returns a different value than was set is an error.
func TestGetOfWrongValueCountsErrors(t *testing.T) {
	nodes, _ := startCluster(t, 3)
	cfg := testConfig(nodes)
	if _, err := Run(cfg); err != nil { // stores "value_<i>"
		t.Fatal(err)
	}

	cfg.ValueSize = 50 // now the client expects "value_<i>xxx..."
	workers, err := newWorkers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)
	p := runPhase("GET", workers, protocol.OpGet, cfg)
	if p.Errors != cfg.Ops {
		t.Errorf("errors %d, want %d", p.Errors, cfg.Ops)
	}
	if !strings.Contains(p.FirstError, "wrong value") {
		t.Errorf("first error %q, want a wrong-value error", p.FirstError)
	}
}

// If a node goes down mid-run, its requests fail and are counted; the other
// nodes' requests still succeed.
func TestNodeDownCountsErrors(t *testing.T) {
	nodes, _ := startCluster(t, 2)

	// A third "node" that accepts connections, then closes them all.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(store.New(1))
	go srv.Serve(ln)
	nodes = append(nodes, ln.Addr().String())

	cfg := testConfig(nodes)
	workers, err := newWorkers(cfg) // connects while the node is still up
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)
	srv.Close() // now it's down: open connections are closed, new ones refused

	p := runPhase("SET", workers, protocol.OpSet, cfg)
	if p.Errors != p.PerNode[2] || p.Errors == 0 {
		t.Errorf("errors %d, want exactly the %d requests sent to the dead node", p.Errors, p.PerNode[2])
	}
	if p.Ops != cfg.Ops || len(p.Latencies) != cfg.Ops-p.Errors {
		t.Errorf("ops %d, successes %d; want %d, %d", p.Ops, len(p.Latencies), cfg.Ops, cfg.Ops-p.Errors)
	}
}

// An unreachable node stops the run before it starts.
func TestRunNodeUnreachable(t *testing.T) {
	nodes, _ := startCluster(t, 2)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	ln.Close() // nothing listens here any more

	_, err = Run(testConfig(append(nodes, dead)))
	if err == nil || !strings.Contains(err.Error(), dead) {
		t.Errorf("got error %v, want one naming %s", err, dead)
	}
}

func TestConfigValidation(t *testing.T) {
	good := Config{Nodes: []string{"a:1"}, Conns: 2, Ops: 10, Timeout: time.Second}
	cases := map[string]func(*Config){
		"no nodes":       func(c *Config) { c.Nodes = nil },
		"zero conns":     func(c *Config) { c.Conns = 0 },
		"ops < conns":    func(c *Config) { c.Ops = 1 },
		"negative value": func(c *Config) { c.ValueSize = -1 },
		"huge value":     func(c *Config) { c.ValueSize = protocol.MaxValueLen + 1 },
		"no timeout":     func(c *Config) { c.Timeout = 0 },
	}
	if err := good.validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	for name, breakIt := range cases {
		c := good
		breakIt(&c)
		if c.validate() == nil {
			t.Errorf("%s: accepted, want an error", name)
		}
	}
}

func TestPercentile(t *testing.T) {
	p := Phase{}
	for i := 1; i <= 100; i++ {
		p.Latencies = append(p.Latencies, time.Duration(i))
	}
	for q, want := range map[float64]time.Duration{0.01: 1, 0.5: 50, 0.99: 99, 0.999: 100, 1: 100} {
		if got := p.Percentile(q); got != want {
			t.Errorf("Percentile(%v) = %v, want %v", q, got, want)
		}
	}
	if got := p.AvgLatency(); got != 50 { // (1+...+100)/100 = 50.5, truncated
		t.Errorf("AvgLatency = %v, want 50", got)
	}
}

func TestKeyAndValueFormat(t *testing.T) {
	if got := string(appendKey(nil, 42)); got != "key_42" {
		t.Errorf("key = %q, want key_42", got)
	}
	if got := string(appendValue(nil, 42, nil)); got != "value_42" {
		t.Errorf("unpadded value = %q, want value_42", got)
	}
	if got := string(appendValue(nil, 42, []byte("xxxxxxxxxxxx"))); got != "value_42xxxx" {
		t.Errorf("padded value = %q, want value_42xxxx", got)
	}
}

// The client's timed loop must not allocate: allocations would wake the
// garbage collector mid-run and add noise to the latencies.
//
// The servers run in this same process and AllocsPerRun counts everything,
// so the limits include the server's own allocations: 0 per GET, and 2 per
// SET (store.Set copies the key and the value). Anything above that is the
// client's.
func TestTimedLoopDoesNotAllocate(t *testing.T) {
	nodes, _ := startCluster(t, 3)
	cfg := testConfig(nodes)
	cfg.Conns = 1
	workers, err := newWorkers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)
	w := workers[0]
	deadline := time.Now().Add(cfg.Timeout)
	serverAllocs := map[byte]float64{protocol.OpSet: 2, protocol.OpGet: 0}
	for _, op := range []byte{protocol.OpSet, protocol.OpGet} {
		w.reset(deadline)
		w.run(op, deadline) // warm up: buffers grow to their final size
		allocs := testing.AllocsPerRun(3, func() {
			w.reset(deadline)
			w.run(op, deadline)
		})
		perOp := allocs / float64(len(w.owners))
		if clientAllocs := perOp - serverAllocs[op]; clientAllocs > 0.01 {
			t.Errorf("%s: %.3f allocations per request in the client, want 0", opName(op), clientAllocs)
		}
	}
}

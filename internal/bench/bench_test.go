package bench

import (
	"bytes"
	"net"
	"strings"
	"sync/atomic"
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
	return Config{Nodes: nodes, Conns: 8, Duration: 300 * time.Millisecond, Timeout: 10 * time.Second}
}

// A normal run: every request succeeds, the counts add up, each phase lasts
// about as long as configured, and each node gets about a third of the keys.
func TestRunAgainstCluster(t *testing.T) {
	nodes, stores := startCluster(t, 3)
	cfg := testConfig(nodes)
	res, err := Run(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []Phase{res.Set, res.Get} {
		if p.Ops == 0 || p.Errors != 0 || p.OK != p.Ops {
			t.Errorf("%s: ops %d, errors %d, successes %d; want ops > 0, no errors, every op successful (first error: %s)",
				p.Name, p.Ops, p.Errors, p.OK, p.FirstError)
		}
		if p.Elapsed < cfg.Duration || p.Elapsed > cfg.Duration+time.Second {
			t.Errorf("%s lasted %v, want about %v", p.Name, p.Elapsed, cfg.Duration)
		}
		if p.Throughput() <= 0 || p.AvgLatency() <= 0 {
			t.Errorf("%s: throughput %.0f, avg latency %v; want both > 0", p.Name, p.Throughput(), p.AvgLatency())
		}
	}
	if res.Total.Ops != res.Set.Ops+res.Get.Ops || res.Total.Elapsed != res.Set.Elapsed+res.Get.Elapsed {
		t.Errorf("TOTAL doesn't add up: ops %d, elapsed %v", res.Total.Ops, res.Total.Elapsed)
	}

	// Every SET wrote a new key, so the servers hold exactly one key per SET.
	total := 0
	for i, st := range stores {
		share := float64(st.Len()) / float64(res.Set.Ops)
		if share < 0.25 || share > 0.42 {
			t.Errorf("node %d holds %.1f%% of the keys, want about a third", i, 100*share)
		}
		if res.Set.PerNode[i] != st.Len() {
			t.Errorf("node %d: client sent %d SETs, server holds %d keys", i, res.Set.PerNode[i], st.Len())
		}
		total += st.Len()
	}
	if total != res.Set.Ops {
		t.Errorf("servers hold %d keys in total, want %d (one per SET)", total, res.Set.Ops)
	}
}

// Values are padded to ValueSize, and the servers store them in full.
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
	for _, w := range workers {
		w.written = 100 // pretend a SET phase ran; the servers are actually empty
	}

	p := runPhase("GET", workers, protocol.OpGet, cfg)
	if p.Ops == 0 || p.Errors != p.Ops || p.OK != 0 || p.Throughput() != 0 {
		t.Errorf("ops %d, errors %d, successes %d, throughput %.0f; want every op to fail",
			p.Ops, p.Errors, p.OK, p.Throughput())
	}
	if !strings.Contains(p.FirstError, "unexpected status 1") {
		t.Errorf("first error %q, want it to mention NOT_FOUND (status 1)", p.FirstError)
	}
}

// A GET that returns a different value than was set is an error.
func TestGetOfWrongValueCountsErrors(t *testing.T) {
	nodes, _ := startCluster(t, 3)
	cfg := testConfig(nodes)
	workers, err := newWorkers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)

	runPhase("SET", workers, protocol.OpSet, cfg) // stores "value_<n>"
	for _, w := range workers {
		w.pad = bytes.Repeat([]byte{'x'}, 50) // now the client expects "value_<n>xxx..."
	}
	p := runPhase("GET", workers, protocol.OpGet, cfg)
	if p.Ops == 0 || p.Errors != p.Ops {
		t.Errorf("ops %d, errors %d; want every op to fail", p.Ops, p.Errors)
	}
	if !strings.Contains(p.FirstError, "wrong value") {
		t.Errorf("first error %q, want a wrong-value error", p.FirstError)
	}
}

// If a node goes down mid-run, its requests fail and are counted; the other
// nodes' requests still succeed.
func TestNodeDownCountsErrors(t *testing.T) {
	nodes, _ := startCluster(t, 2)

	// A third node that goes down after the client has connected.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(store.New(1))
	go srv.Serve(ln)
	nodes = append(nodes, ln.Addr().String())

	cfg := testConfig(nodes)
	workers, err := newWorkers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeWorkers(workers)
	srv.Close() // open connections are closed, new ones refused

	p := runPhase("SET", workers, protocol.OpSet, cfg)
	if p.Errors == 0 || p.Errors != p.PerNode[2] {
		t.Errorf("errors %d, want exactly the %d requests sent to the dead node", p.Errors, p.PerNode[2])
	}
	if successes := p.OK; successes == 0 || successes != p.Ops-p.Errors {
		t.Errorf("successes %d, want ops - errors = %d (> 0)", successes, p.Ops-p.Errors)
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
	good := Config{Nodes: []string{"a:1"}, Conns: 2, Duration: time.Second, Timeout: time.Second}
	cases := map[string]func(*Config){
		"no nodes":       func(c *Config) { c.Nodes = nil },
		"zero conns":     func(c *Config) { c.Conns = 0 },
		"zero duration":  func(c *Config) { c.Duration = 0 },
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

// Throughput and average latency count successful requests only, and
// combining phases adds them up exactly.
func TestThroughputAndAverage(t *testing.T) {
	set := Phase{Ops: 5, Errors: 1, OK: 4, LatencySum: 10 * time.Millisecond, Elapsed: 2 * time.Second}
	get := Phase{Ops: 6, OK: 6, LatencySum: 30 * time.Millisecond, Elapsed: 3 * time.Second}
	if got := set.AvgLatency(); got != 2500*time.Microsecond {
		t.Errorf("SET avg = %v, want 2.5ms", got)
	}
	if got := set.Throughput(); got != 2 {
		t.Errorf("SET throughput = %v, want 2 (4 successes / 2 s)", got)
	}
	total := combine("TOTAL", set, get)
	if total.Ops != 11 || total.OK != 10 || total.AvgLatency() != 4*time.Millisecond || total.Throughput() != 2 {
		t.Errorf("TOTAL: ops %d, ok %d, avg %v, throughput %v; want 11, 10, 4ms, 2",
			total.Ops, total.OK, total.AvgLatency(), total.Throughput())
	}
	if (&Phase{}).AvgLatency() != 0 || (&Phase{}).Throughput() != 0 {
		t.Error("an empty phase must report 0")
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

// The client's timed loop must not allocate. AllocsPerRun also counts the
// in-process servers: 2 allocations per SET (store.Set's copies), 0 per GET.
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
	deadline := time.Now().Add(time.Minute)

	runFor := func(op byte) {
		var stop atomic.Bool
		w.reset(deadline)
		timer := time.AfterFunc(100*time.Millisecond, func() { stop.Store(true) })
		w.run(op, &stop, deadline)
		timer.Stop()
	}
	serverAllocs := map[byte]float64{protocol.OpSet: 2, protocol.OpGet: 0}
	for _, op := range []byte{protocol.OpSet, protocol.OpGet} {
		runFor(op) // warm up: buffers grow to their final size
		allocs := testing.AllocsPerRun(1, func() { runFor(op) })
		perOp := allocs / float64(w.ops)
		if clientAllocs := perOp - serverAllocs[op]; clientAllocs > 0.01 {
			t.Errorf("%s: %.3f allocations per request in the client, want 0 (%d requests)", opName(op), clientAllocs, w.ops)
		}
	}
}

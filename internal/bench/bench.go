// Package bench is the benchmark client: it drives the KV cluster with many
// concurrent connections and reports throughput, latency and errors.
//
// The load is a closed loop: every worker has exactly one request in flight.
// It sends a request, waits for the whole reply, checks it, and only then
// sends the next one. No pipelining and no multi-key requests. Throughput
// comes from running many workers at once (-conns), one goroutine each.
//
// A run has two phases over the same keys:
//
//	SET  key_0 .. key_{N-1}, each to "value_<i>" (padded to -value-size)
//	GET  the same keys, checking every returned value
//
// so a 0% error rate means every value really came back intact.
package bench

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/ring"
)

// RingVNodes is the number of points each node gets on the consistent hash
// ring. 150 keeps every node within a few percent of a third of the keys.
const RingVNodes = 150

// Config describes one benchmark run.
type Config struct {
	Nodes     []string      // node addresses (host:port)
	Conns     int           // workers, i.e. requests in flight at once
	Ops       int           // requests per phase, split evenly across the workers
	ValueSize int           // pad values to at least this many bytes; 0 = "value_<i>" like the original script
	Timeout   time.Duration // a phase still running after this long fails its remaining requests
}

func (c *Config) validate() error {
	switch {
	case len(c.Nodes) == 0:
		return errors.New("no nodes given")
	case c.Conns < 1:
		return errors.New("conns must be at least 1")
	case c.Ops < c.Conns:
		return fmt.Errorf("ops (%d) must be at least conns (%d), so every worker has work", c.Ops, c.Conns)
	case c.ValueSize < 0 || c.ValueSize > protocol.MaxValueLen:
		return fmt.Errorf("value size must be between 0 and %d", protocol.MaxValueLen)
	case c.Timeout <= 0:
		return errors.New("timeout must be positive")
	}
	if len(c.Nodes) > 255 {
		return errors.New("at most 255 nodes") // node indexes are stored as uint8
	}
	return nil
}

// Run connects to the cluster, runs the SET phase then the GET phase, and
// returns their results. It returns an error only if the run couldn't start
// (bad config, or a node unreachable); failed requests are counted in the
// results instead.
func Run(cfg Config) (*Result, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	workers, err := newWorkers(cfg)
	if err != nil {
		return nil, err
	}
	defer closeWorkers(workers)

	res := &Result{Config: cfg}
	res.Set = runPhase("SET", workers, protocol.OpSet, cfg)
	res.Get = runPhase("GET", workers, protocol.OpGet, cfg)
	res.Total = combine("TOTAL", res.Set, res.Get)
	return res, nil
}

// worker is one closed-loop client: one goroutine with one connection to
// each node and one request in flight at a time.
type worker struct {
	nodes  []*nodeConn
	first  int     // this worker's keys are key_<first> .. key_<first+len(owners)-1>
	owners []uint8 // owners[i]: index of the node that owns key_<first+i>
	pad    []byte  // filler that brings values up to the configured size

	// Results of the current phase.
	latencies []time.Duration // of successful requests
	errors    int
	firstErr  error
	perNode   []int // requests sent to each node

	// Buffers reused for every request, so the timed loop allocates nothing
	// and the garbage collector has no reason to run during a phase.
	key, value, req, reply []byte
}

// nodeConn is a worker's connection to one node.
type nodeConn struct {
	addr string
	conn net.Conn // nil after an I/O error, until the next request redials
	r    *bufio.Reader
}

// newWorkers opens every connection and works out which node owns each key,
// all before any timer starts, so setup cost never counts as request time.
func newWorkers(cfg Config) ([]*worker, error) {
	rg := ring.New(RingVNodes)
	nodeIndex := make(map[string]uint8, len(cfg.Nodes))
	for i, addr := range cfg.Nodes {
		if _, dup := nodeIndex[addr]; dup {
			return nil, fmt.Errorf("node %s listed twice", addr)
		}
		rg.Add(addr)
		nodeIndex[addr] = uint8(i)
	}

	pad := bytes.Repeat([]byte{'x'}, cfg.ValueSize)
	workers := make([]*worker, cfg.Conns)
	next := 0
	for w := range workers {
		// Split Ops as evenly as possible: the first Ops%Conns workers get one extra key.
		count := cfg.Ops / cfg.Conns
		if w < cfg.Ops%cfg.Conns {
			count++
		}
		wk := &worker{
			first:     next,
			owners:    make([]uint8, count),
			pad:       pad,
			latencies: make([]time.Duration, 0, count),
			perNode:   make([]int, len(cfg.Nodes)),
		}
		next += count
		workers[w] = wk

		for i := range wk.owners {
			wk.key = appendKey(wk.key[:0], wk.first+i)
			wk.owners[i] = nodeIndex[rg.Get(string(wk.key))]
		}
		// Dial one connection at a time: hundreds of simultaneous connection
		// attempts can overflow the server's queue of pending connections.
		for _, addr := range cfg.Nodes {
			nc := &nodeConn{addr: addr}
			if err := nc.dial(); err != nil {
				closeWorkers(workers[:w+1])
				return nil, err
			}
			wk.nodes = append(wk.nodes, nc)
		}
	}
	return workers, nil
}

func closeWorkers(workers []*worker) {
	for _, w := range workers {
		if w == nil {
			continue
		}
		for _, nc := range w.nodes {
			nc.close()
		}
	}
}

func (nc *nodeConn) dial() error {
	c, err := net.DialTimeout("tcp", nc.addr, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", nc.addr, err)
	}
	// TCP_NODELAY (Go's default, set explicitly as on the server): send each
	// small request immediately instead of waiting to combine it with more data.
	c.(*net.TCPConn).SetNoDelay(true)
	nc.conn = c
	nc.r = bufio.NewReaderSize(c, 4096)
	return nil
}

func (nc *nodeConn) close() {
	if nc.conn != nil {
		nc.conn.Close()
		nc.conn = nil
	}
}

// runPhase runs one phase on all workers at once and gathers the results.
func runPhase(name string, workers []*worker, op byte, cfg Config) Phase {
	// One deadline for the whole phase instead of one per request: setting a
	// deadline costs a runtime timer update, which would be measurable at
	// hundreds of thousands of requests per second.
	deadline := time.Now().Add(cfg.Timeout)

	var ready, done sync.WaitGroup
	start := make(chan struct{})
	for _, w := range workers {
		ready.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			w.reset(deadline)
			ready.Done()
			<-start // all workers begin at the same moment
			w.run(op, deadline)
		}()
	}
	ready.Wait()
	t0 := time.Now()
	close(start)
	done.Wait()
	elapsed := time.Since(t0)

	p := Phase{Name: name, Elapsed: elapsed, PerNode: make([]int, len(cfg.Nodes))}
	for _, w := range workers {
		p.Errors += w.errors
		if p.FirstError == "" && w.firstErr != nil {
			p.FirstError = w.firstErr.Error()
		}
		for i, n := range w.perNode {
			p.PerNode[i] += n
			p.Ops += n
		}
		p.Latencies = append(p.Latencies, w.latencies...)
	}
	p.sortLatencies()
	return p
}

func (w *worker) reset(deadline time.Time) {
	w.latencies = w.latencies[:0]
	w.errors = 0
	w.firstErr = nil
	clear(w.perNode)
	for _, nc := range w.nodes {
		if nc.conn != nil {
			nc.conn.SetDeadline(deadline)
		}
	}
}

// run is the timed loop: one request at a time, each to the node owning its key.
func (w *worker) run(op byte, deadline time.Time) {
	for i, owner := range w.owners {
		n := w.first + i
		w.key = appendKey(w.key[:0], n)
		w.value = appendValue(w.value[:0], n, w.pad)
		w.req = protocol.AppendRequest(w.req[:0], op, w.key, w.value)
		w.perNode[owner]++

		start := time.Now()
		err := w.do(w.nodes[owner], op, deadline)
		latency := time.Since(start)

		if err != nil {
			w.errors++
			if w.firstErr == nil {
				w.firstErr = fmt.Errorf("%s %s on %s: %w", opName(op), w.key, w.nodes[owner].addr, err)
			}
			continue
		}
		w.latencies = append(w.latencies, latency)
	}
}

var (
	errBadStatus = errors.New("unexpected status")
	errBadValue  = errors.New("wrong value")
)

// do sends w.req to nc, waits for the reply and checks it.
func (w *worker) do(nc *nodeConn, op byte, deadline time.Time) error {
	if nc.conn == nil {
		// An earlier I/O error closed this connection: open a new one.
		if err := nc.dial(); err != nil {
			return err
		}
		nc.conn.SetDeadline(deadline)
	}
	if _, err := nc.conn.Write(w.req); err != nil {
		nc.close()
		return err
	}
	status, value, err := protocol.ReadResponse(nc.r, op, w.reply)
	if err != nil {
		// The reply may be half-read, so the stream can't be trusted any more.
		nc.close()
		return err
	}
	if value != nil {
		w.reply = value[:0] // keep the (possibly grown) buffer for the next reply
	}
	if status != protocol.StatusOK {
		return fmt.Errorf("%w %d", errBadStatus, status)
	}
	if op == protocol.OpGet && !bytes.Equal(value, w.value) {
		return fmt.Errorf("%w: got %.40q, want %.40q", errBadValue, value, w.value)
	}
	return nil
}

// appendKey appends "key_<n>", the original script's key format.
func appendKey(dst []byte, n int) []byte {
	return strconv.AppendInt(append(dst, "key_"...), int64(n), 10)
}

// appendValue appends "value_<n>", padded with pad up to len(pad) bytes. The
// index at the front makes every value different, so a reply carrying
// another key's value is caught.
func appendValue(dst []byte, n int, pad []byte) []byte {
	dst = strconv.AppendInt(append(dst, "value_"...), int64(n), 10)
	if len(dst) < len(pad) {
		dst = append(dst, pad[len(dst):]...)
	}
	return dst
}

func opName(op byte) string {
	if op == protocol.OpSet {
		return "SET"
	}
	return "GET"
}

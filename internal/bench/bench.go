// Package bench is the benchmark client.
//
// Each worker keeps exactly one request in flight (closed loop, no
// pipelining). A run has two timed phases: SET writes new keys
// key_<n> = "value_<n>", then GET reads them back and checks every value.
// Throughput is completed requests / elapsed time.
package bench

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/ring"
)

// RingVNodes is the number of virtual nodes per node on the hash ring.
const RingVNodes = 150

// Config describes one benchmark run.
type Config struct {
	Nodes     []string      // node addresses (host:port)
	Conns     int           // workers = requests in flight
	Duration  time.Duration // length of each phase
	ValueSize int           // pad values to this many bytes (0: "value_<n>")
	Timeout   time.Duration // fail requests unanswered this long after the phase ends
}

func (c *Config) validate() error {
	switch {
	case len(c.Nodes) == 0:
		return errors.New("no nodes given")
	case c.Conns < 1:
		return errors.New("conns must be at least 1")
	case c.Duration <= 0:
		return errors.New("duration must be positive")
	case c.ValueSize < 0 || c.ValueSize > protocol.MaxValueLen:
		return fmt.Errorf("value size must be between 0 and %d", protocol.MaxValueLen)
	case c.Timeout <= 0:
		return errors.New("timeout must be positive")
	}
	return nil
}

// Run runs the SET phase then the GET phase. It returns an error only if the
// run can't start; failed requests are counted in the results.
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

// worker is one closed-loop client with a connection to every node.
type worker struct {
	id, stride int // writes key_<id>, key_<id+stride>, ...
	nodes      []*nodeConn
	table      *ring.Table
	pad        []byte
	written    int // keys written by the SET phase

	// Results of the current phase.
	ops      int
	errors   int
	firstErr error
	perNode  []int
	ok       int
	latSum   time.Duration

	// Reused buffers: the timed loop allocates nothing.
	key, value, req, reply []byte
}

type nodeConn struct {
	addr string
	conn net.Conn // nil after an I/O error until the next request redials
	r    *bufio.Reader
}

// newWorkers builds the routing table and opens every connection up front.
func newWorkers(cfg Config) ([]*worker, error) {
	rg := ring.New(RingVNodes)
	seen := make(map[string]bool, len(cfg.Nodes))
	for _, addr := range cfg.Nodes {
		if seen[addr] {
			return nil, fmt.Errorf("node %s listed twice", addr)
		}
		seen[addr] = true
		rg.Add(addr)
	}
	table := rg.Table(cfg.Nodes)

	pad := bytes.Repeat([]byte{'x'}, cfg.ValueSize)
	workers := make([]*worker, cfg.Conns)
	for w := range workers {
		wk := &worker{id: w, stride: cfg.Conns, table: table, pad: pad, perNode: make([]int, len(cfg.Nodes))}
		workers[w] = wk
		// Dial sequentially so the servers' accept queues don't overflow.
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

// runPhase runs all workers for cfg.Duration and merges their results.
func runPhase(name string, workers []*worker, op byte, cfg Config) Phase {
	var stop atomic.Bool
	// One deadline per connection for the whole phase: per-request deadlines
	// would update a runtime timer on every request.
	deadline := time.Now().Add(cfg.Duration + cfg.Timeout)

	var ready, done sync.WaitGroup
	start := make(chan struct{})
	for _, w := range workers {
		ready.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			w.reset(deadline)
			ready.Done()
			<-start
			w.run(op, &stop, deadline)
		}()
	}
	ready.Wait()
	t0 := time.Now()
	close(start)
	timer := time.AfterFunc(cfg.Duration, func() { stop.Store(true) })
	done.Wait()
	elapsed := time.Since(t0)
	timer.Stop()

	p := Phase{Name: name, Elapsed: elapsed, PerNode: make([]int, len(cfg.Nodes))}
	for _, w := range workers {
		p.Ops += w.ops
		p.Errors += w.errors
		if p.FirstError == "" && w.firstErr != nil {
			p.FirstError = w.firstErr.Error()
		}
		for i, n := range w.perNode {
			p.PerNode[i] += n
		}
		p.OK += w.ok
		p.LatencySum += w.latSum
	}
	return p
}

func (w *worker) reset(deadline time.Time) {
	w.ops, w.errors, w.firstErr = 0, 0, nil
	clear(w.perNode)
	w.ok, w.latSum = 0, 0
	for _, nc := range w.nodes {
		if nc.conn != nil {
			nc.conn.SetDeadline(deadline)
		}
	}
}

// run sends one request at a time, each to its key's owner, until stop is set.
func (w *worker) run(op byte, stop *atomic.Bool, deadline time.Time) {
	if op == protocol.OpGet && w.written == 0 {
		return
	}
	for i := 0; !stop.Load(); i++ {
		n := i // SET: a new key each time
		if op == protocol.OpGet {
			n = i % w.written // GET: cycle through this worker's keys
		}
		k := w.id + n*w.stride
		w.key = appendKey(w.key[:0], k)
		w.value = appendValue(w.value[:0], k, w.pad)
		w.req = protocol.AppendRequest(w.req[:0], op, w.key, w.value)
		owner := w.table.Owner(w.key)
		w.perNode[owner]++
		w.ops++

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
		w.ok++
		w.latSum += latency
	}
	if op == protocol.OpSet {
		w.written = w.ops
	}
}

var (
	errBadStatus = errors.New("unexpected status")
	errBadValue  = errors.New("wrong value")
)

// do sends w.req to nc, reads the reply and checks it.
func (w *worker) do(nc *nodeConn, op byte, deadline time.Time) error {
	if nc.conn == nil {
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
		nc.close() // the stream may be half-read
		return err
	}
	if value != nil {
		w.reply = value[:0]
	}
	if status != protocol.StatusOK {
		return fmt.Errorf("%w %d", errBadStatus, status)
	}
	if op == protocol.OpGet && !bytes.Equal(value, w.value) {
		return fmt.Errorf("%w: got %.40q, want %.40q", errBadValue, value, w.value)
	}
	return nil
}

// appendKey appends "key_<n>".
func appendKey(dst []byte, n int) []byte {
	return strconv.AppendInt(append(dst, "key_"...), int64(n), 10)
}

// appendValue appends "value_<n>", padded with pad to len(pad) bytes.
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

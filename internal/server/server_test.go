package server

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/store"
	"strings"
	"sync"
	"testing"
	"time"
)

// testServer is what the tests need from a server: Server and EpollServer
// both have it.
type testServer interface {
	Serve(net.Listener) error
	Close()
}

// newTestServer makes the server under test. On Linux, KV_TEST_EPOLL=1
// switches it to EpollServer (see epoll_linux_test.go).
var newTestServer = func(st *store.Store) testServer { return New(st) }

// startServer runs a server on a free port and stops it when the test ends.
func startServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(store.New(16))
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v after Close, want nil", err)
		}
	})
	return ln.Addr().String()
}

// testClient sends one request at a time and waits for the reply, like the benchmark.
type testClient struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func dial(t *testing.T, addr string) *testClient {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second)) // fail instead of hanging
	t.Cleanup(func() { conn.Close() })
	return &testClient{t: t, conn: conn, r: bufio.NewReader(conn)}
}

// try sends one request and reads its reply. Safe to call from any goroutine.
func (c *testClient) try(op byte, key, value string) (byte, string, error) {
	if _, err := c.conn.Write(protocol.AppendRequest(nil, op, []byte(key), []byte(value))); err != nil {
		return 0, "", err
	}
	status, v, err := protocol.ReadResponse(c.r, op, nil)
	return status, string(v), err
}

// do is try for the test's own goroutine: it stops the test on an I/O error.
func (c *testClient) do(op byte, key, value string) (byte, string) {
	c.t.Helper()
	status, v, err := c.try(op, key, value)
	if err != nil {
		c.t.Fatalf("request failed: %v", err)
	}
	return status, v
}

func TestServerSetGet(t *testing.T) {
	c := dial(t, startServer(t))

	if status, _ := c.do(protocol.OpGet, "k", ""); status != protocol.StatusNotFound {
		t.Errorf("GET before SET: status %d, want NOT_FOUND", status)
	}
	cases := []struct{ key, value string }{
		{"k", "v1"},
		{"k", "v2"}, // overwrite
		{"empty", ""},
		{"bin\x00", "\x00\xff\x00"},
		{"big", strings.Repeat("x", protocol.MaxValueLen)}, // larger than the connection buffers
	}
	for _, tc := range cases {
		if status, _ := c.do(protocol.OpSet, tc.key, tc.value); status != protocol.StatusOK {
			t.Errorf("SET %q: status %d, want OK", tc.key, status)
		}
		status, got := c.do(protocol.OpGet, tc.key, "")
		if status != protocol.StatusOK || got != tc.value {
			t.Errorf("GET %q: status %d, value %.20q; want OK, %.20q", tc.key, status, got, tc.value)
		}
	}
}

// All connections share one store.
func TestServerSharedAcrossConnections(t *testing.T) {
	addr := startServer(t)
	dial(t, addr).do(protocol.OpSet, "k", "v")
	if status, v := dial(t, addr).do(protocol.OpGet, "k", ""); status != protocol.StatusOK || v != "v" {
		t.Errorf("GET on a second connection: status %d, value %q", status, v)
	}
}

// A malformed request gets an ERR reply, then the server closes the connection.
func TestServerRejectsMalformedRequest(t *testing.T) {
	addr := startServer(t)
	tooLarge := []byte{protocol.OpSet, 0, 1, 'k', 0xff, 0xff, 0xff, 0xff}
	for name, frame := range map[string][]byte{
		"unknown op":      {9, 0, 1, 'k'},
		"value too large": tooLarge,
	} {
		c := dial(t, addr)
		c.conn.Write(frame)
		reply, err := io.ReadAll(c.r) // reads until the server closes
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(reply, []byte{protocol.StatusErr}) {
			t.Errorf("%s: got reply % x then close, want 02 then close", name, reply)
		}
	}
}

// Many clients at once, each checking its own keys. Run with -race.
func TestServerConcurrentClients(t *testing.T) {
	addr := startServer(t)
	const clients, ops = 16, 300
	var wg sync.WaitGroup
	for id := range clients {
		c := dial(t, addr) // dial here: t.Fatal only works on the test goroutine
		wg.Go(func() {
			for i := range ops {
				key := fmt.Sprintf("c%d_k%d", id, i)
				if status, _, err := c.try(protocol.OpSet, key, key+"_v"); err != nil || status != protocol.StatusOK {
					t.Errorf("SET %s: status %d, err %v", key, status, err)
					return
				}
				if status, v, err := c.try(protocol.OpGet, key, ""); err != nil || status != protocol.StatusOK || v != key+"_v" {
					t.Errorf("GET %s: status %d, value %q, err %v", key, status, v, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// Close disconnects existing clients and makes Serve return.
func TestServerClose(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(store.New(1))
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()

	c := dial(t, ln.Addr().String())
	c.do(protocol.OpSet, "k", "v") // make sure the connection is being served
	srv.Close()

	if err := <-done; err != nil {
		t.Errorf("Serve returned %v, want nil", err)
	}
	if _, err := c.r.ReadByte(); err == nil {
		t.Error("connection still open after Close")
	}
}

// loopReader replays the same bytes forever: an endless stream of requests.
type loopReader struct {
	data []byte
	off  int
}

func (l *loopReader) Read(p []byte) (int, error) {
	n := copy(p, l.data[l.off:])
	l.off = (l.off + n) % len(l.data)
	return n, nil
}

// Benchmarks of the full per-request server path (decode, store, encode,
// flush) without a network, to see its CPU cost and allocations.
func BenchmarkServeGet(b *testing.B) {
	benchServe(b, protocol.AppendRequest(nil, protocol.OpGet, []byte("key_12345"), nil))
}

func BenchmarkServeSet(b *testing.B) {
	benchServe(b, protocol.AppendRequest(nil, protocol.OpSet, []byte("key_12345"), []byte("value_12345")))
}

func benchServe(b *testing.B, request []byte) {
	st := store.New(256)
	st.Set([]byte("key_12345"), []byte("value_12345"))
	sess := &session{
		req:   protocol.NewRequestReader(bufio.NewReaderSize(&loopReader{data: request}, connBufferSize)),
		w:     bufio.NewWriterSize(io.Discard, connBufferSize),
		store: st,
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := sess.serveOne(); err != nil {
			b.Fatal(err)
		}
	}
}

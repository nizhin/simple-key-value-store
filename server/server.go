package main

import (
	"bufio"
	"errors"
	"net"
	"sync"
)

// connBufferSize is the size of each connection's read and write buffers.
// Requests and replies in the benchmark are tens of bytes, so 16 KiB is
// plenty; larger values still work (they're read straight through).
const connBufferSize = 16 << 10

// Server serves the KV protocol over TCP, one goroutine per connection.
//
// Go's runtime multiplexes those goroutines over epoll (Linux) or kqueue
// (macOS), so this gets the efficiency of an event-driven server while the
// code reads like simple blocking I/O, and it runs on every CPU core.
type Server struct {
	store *Store

	mu     sync.Mutex // guards the fields below; never taken per request
	ln     net.Listener
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup // one count per running connection goroutine
}

func NewServer(store *Store) *Server {
	return &Server{store: store, conns: make(map[net.Conn]struct{})}
}

// Serve accepts connections on ln until Close is called, then returns nil.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ln.Close()
		return nil
	}
	s.ln = ln
	s.mu.Unlock()

	for {
		c, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			return err
		}
		if !s.track(c) {
			c.Close()
			return nil
		}
		go s.handle(c)
	}
}

// Close stops accepting, closes every open connection and waits for their
// goroutines to finish.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
	}
	for c := range s.conns {
		c.Close() // unblocks the goroutine's pending Read
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// track registers a new connection; it reports false if the server is closing.
func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	s.wg.Add(1)
	return true
}

func (s *Server) handle(c net.Conn) {
	defer s.wg.Done()
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()

	if tc, ok := c.(*net.TCPConn); ok {
		// Go already enables TCP_NODELAY; it's set explicitly because the
		// design depends on it. Without it, the kernel may hold back a small
		// reply hoping to combine it with later data (Nagle's algorithm), but
		// the client sends nothing until it gets the reply, so both would wait.
		tc.SetNoDelay(true)
	}
	sess := newSession(c, s.store)
	for {
		if err := sess.serveOne(); err != nil {
			return // client closed the connection, or it broke: either way we're done
		}
	}
}

// session holds the per-connection state: buffered I/O and the reused
// request buffer. Nothing in it is shared with other connections.
type session struct {
	req   *requestReader
	w     *bufio.Writer
	store *Store
}

func newSession(c net.Conn, store *Store) *session {
	return &session{
		req:   newRequestReader(bufio.NewReaderSize(c, connBufferSize)),
		w:     bufio.NewWriterSize(c, connBufferSize),
		store: store,
	}
}

// serveOne reads one request, runs it and sends the reply. A non-nil error
// means the connection is finished (closed by the client, broken, or sent a
// malformed request) and should be closed.
func (s *session) serveOne() error {
	op, key, value, err := s.req.next()
	if err != nil {
		if errors.Is(err, errUnknownOp) || errors.Is(err, errValueTooLarge) {
			// Tell the client why, then hang up: after a malformed request
			// there's no reliable way to find where the next one starts.
			s.w.WriteByte(StatusErr)
			s.w.Flush()
		}
		return err
	}

	switch op {
	case OpSet:
		s.store.Set(key, value)
		err = writeStatus(s.w, StatusOK)
	case OpGet:
		if v, ok := s.store.Get(key); ok {
			err = writeValue(s.w, v)
		} else {
			err = writeStatus(s.w, StatusNotFound)
		}
	}
	if err != nil {
		return err
	}
	// Exactly one Flush, so one write system call, per reply. The client
	// won't send another request until it has this reply, so holding the
	// reply back to combine it with others could only add latency.
	return s.w.Flush()
}

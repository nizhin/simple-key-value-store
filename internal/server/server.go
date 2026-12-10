// Package server serves the KV protocol over TCP.
package server

import (
	"bufio"
	"errors"
	"net"
	"sync"

	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/store"
)

const connBufferSize = 16 << 10

// Server serves a store with one goroutine per connection.
type Server struct {
	store *store.Store

	mu     sync.Mutex // guards the fields below; never taken per request
	ln     net.Listener
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

func New(st *store.Store) *Server {
	return &Server{store: st, conns: make(map[net.Conn]struct{})}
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

// Close stops accepting, closes all connections and waits for their goroutines.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	if s.ln != nil {
		s.ln.Close()
	}
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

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
		tc.SetNoDelay(true) // send each small reply immediately (Go's default, made explicit)
	}
	sess := newSession(c, s.store)
	for {
		if err := sess.serveOne(); err != nil {
			return
		}
	}
}

// session is the per-connection state.
type session struct {
	req   *protocol.RequestReader
	w     *bufio.Writer
	store *store.Store
}

func newSession(c net.Conn, st *store.Store) *session {
	return &session{
		req:   protocol.NewRequestReader(bufio.NewReaderSize(c, connBufferSize)),
		w:     bufio.NewWriterSize(c, connBufferSize),
		store: st,
	}
}

// serveOne handles one request. An error means the connection should close.
func (s *session) serveOne() error {
	op, key, value, err := s.req.Next()
	if err != nil {
		if errors.Is(err, protocol.ErrUnknownOp) || errors.Is(err, protocol.ErrValueTooLarge) {
			// The stream can't be resynced after a bad request: reply ERR and hang up.
			s.w.WriteByte(protocol.StatusErr)
			s.w.Flush()
		}
		return err
	}

	switch op {
	case protocol.OpSet:
		s.store.Set(key, value)
		err = protocol.WriteStatus(s.w, protocol.StatusOK)
	case protocol.OpGet:
		if v, ok := s.store.Get(key); ok {
			err = protocol.WriteValue(s.w, v)
		} else {
			err = protocol.WriteStatus(s.w, protocol.StatusNotFound)
		}
	}
	if err != nil {
		return err
	}
	return s.w.Flush() // one write per reply
}

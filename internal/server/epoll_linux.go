//go:build linux

package server

import (
	"encoding/binary"
	"errors"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"

	"simple-key-value-store/internal/protocol"
	"simple-key-value-store/internal/store"
)

// EpollServer serves the same protocol as Server, but without a goroutine per
// connection. A few event loops, by default one per CPU the Go runtime uses,
// each own an epoll instance and serve every connection registered with it.
//
// Server's goroutines sleep in Go's network poller after each reply, and the
// runtime wakes them through its scheduler when the next request arrives. A
// CPU profile at 256 connections put 20-30% of a node's CPU time in that
// scheduler work. Here a loop that finds a readable connection reads,
// answers and writes in place, so that work disappears.
//
// Each connection still gets exactly one reply per request, written as soon as
// the request is complete: no pipelining or batching is added.
type EpollServer struct {
	store *store.Store
	loops []*loop

	// conns maps a file descriptor to its connection. The acceptor stores an
	// entry before it registers the descriptor with epoll, and only the loop
	// that owns the descriptor reads the entry after that.
	conns []atomic.Pointer[epConn]

	mu       sync.Mutex // guards lfile and closed
	lfile    *os.File   // the listening socket
	closed   bool
	acceptWG sync.WaitGroup
	loopWG   sync.WaitGroup
	next     int // round-robin loop for the next connection; used only by the acceptor
}

type loop struct {
	epfd int
	wake [2]int // pipe; writing to wake[1] makes the loop return from epoll_wait
}

type epConn struct {
	fd      int
	in      []byte // bytes of a request that hasn't fully arrived yet
	out     []byte // reply bytes the kernel hasn't accepted yet
	waitOut bool   // registered for EPOLLOUT because out isn't empty
}

const (
	epollIn  = syscall.EPOLLIN | syscall.EPOLLRDHUP
	epollOut = syscall.EPOLLOUT
)

// NewEpoll returns an EpollServer with the given number of event loops;
// loops <= 0 means runtime.GOMAXPROCS(0).
func NewEpoll(st *store.Store, loops int) (*EpollServer, error) {
	if loops <= 0 {
		loops = runtime.GOMAXPROCS(0)
	}
	var lim syscall.Rlimit
	size := 1 << 16
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim) == nil && lim.Cur > 0 {
		size = int(min(lim.Cur, 1<<20))
	}
	s := &EpollServer{store: st, conns: make([]atomic.Pointer[epConn], size)}
	for range loops {
		l, err := newLoop()
		if err != nil {
			s.closeLoops()
			return nil, err
		}
		s.loops = append(s.loops, l)
	}
	return s, nil
}

func newLoop() (*loop, error) {
	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	l := &loop{epfd: epfd}
	if err := syscall.Pipe2(l.wake[:], syscall.O_NONBLOCK|syscall.O_CLOEXEC); err != nil {
		syscall.Close(epfd)
		return nil, err
	}
	ev := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(l.wake[0])}
	if err := syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, l.wake[0], &ev); err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

func (l *loop) close() {
	syscall.Close(l.wake[0])
	syscall.Close(l.wake[1])
	syscall.Close(l.epfd)
}

func (s *EpollServer) closeLoops() {
	for _, l := range s.loops {
		l.close()
	}
}

// Serve accepts connections on ln until Close is called, then returns nil.
// ln must be a TCP listener; Serve takes over its socket.
func (s *EpollServer) Serve(ln net.Listener) error {
	tl, ok := ln.(*net.TCPListener)
	if !ok {
		ln.Close()
		return errors.New("server: epoll server needs a TCP listener")
	}
	f, err := tl.File() // a duplicate descriptor of the same socket, in blocking mode
	ln.Close()          // the duplicate keeps the socket open
	if err != nil {
		return err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		f.Close()
		return nil
	}
	s.lfile = f
	s.acceptWG.Add(1)
	s.mu.Unlock()
	defer s.acceptWG.Done()

	for _, l := range s.loops {
		s.loopWG.Add(1)
		go s.run(l)
	}

	lfd := int(f.Fd())
	for {
		// A blocking accept: this goroutine's thread waits in the kernel.
		fd, _, err := syscall.Accept4(lfd, syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC)
		if err != nil {
			if s.isClosed() {
				return nil
			}
			if err == syscall.EINTR || err == syscall.ECONNABORTED {
				continue
			}
			return err
		}
		if s.isClosed() {
			syscall.Close(fd)
			return nil
		}
		if err := s.register(fd); err != nil {
			syscall.Close(fd)
		}
	}
}

func (s *EpollServer) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *EpollServer) register(fd int) error {
	if fd >= len(s.conns) {
		return errors.New("server: file descriptor above the table size")
	}
	// See Server.handle for why TCP_NODELAY matters.
	syscall.SetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY, 1)
	s.conns[fd].Store(&epConn{fd: fd})
	l := s.loops[s.next]
	s.next = (s.next + 1) % len(s.loops)
	ev := syscall.EpollEvent{Events: epollIn, Fd: int32(fd)}
	if err := syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_ADD, fd, &ev); err != nil {
		s.conns[fd].Store(nil)
		return err
	}
	return nil
}

// Close stops accepting, closes every open connection and waits for the
// accept loop and the event loops to finish.
func (s *EpollServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.lfile != nil {
		// shutdown wakes the thread blocked in accept; close alone wouldn't.
		syscall.Shutdown(int(s.lfile.Fd()), syscall.SHUT_RD)
	}
	s.mu.Unlock()
	s.acceptWG.Wait()

	for _, l := range s.loops {
		syscall.Write(l.wake[1], []byte{1})
	}
	s.loopWG.Wait()

	// No goroutine touches the table any more.
	for i := range s.conns {
		if c := s.conns[i].Load(); c != nil {
			syscall.Close(c.fd)
			s.conns[i].Store(nil)
		}
	}
	s.closeLoops()
	if s.lfile != nil {
		s.lfile.Close()
	}
}

// run is one event loop.
func (s *EpollServer) run(l *loop) {
	defer s.loopWG.Done()
	events := make([]syscall.EpollEvent, 256)
	buf := make([]byte, connBufferSize)
	for {
		n, err := syscall.EpollWait(l.epfd, events, -1)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			return
		}
		for i := range n {
			ev := &events[i]
			fd := int(ev.Fd)
			if fd == l.wake[0] {
				return // Close was called
			}
			c := s.conns[fd].Load()
			if c == nil {
				continue
			}
			if ev.Events&epollOut != 0 && !s.flush(l, c) {
				continue
			}
			if ev.Events&(epollIn|syscall.EPOLLERR|syscall.EPOLLHUP) != 0 {
				s.readable(l, c, buf)
			}
		}
	}
}

// readable reads what has arrived on c, answers every complete request in it
// and writes the replies. buf is the loop's read buffer.
func (s *EpollServer) readable(l *loop, c *epConn, buf []byte) {
	n, err := syscall.Read(c.fd, buf)
	if err != nil {
		if err == syscall.EAGAIN || err == syscall.EINTR {
			return
		}
		s.closeConn(l, c)
		return
	}
	if n == 0 {
		s.closeConn(l, c) // the client closed the connection
		return
	}

	data := buf[:n]
	if len(c.in) > 0 {
		// The start of this request arrived in an earlier read.
		c.in = append(c.in, data...)
		data = c.in
	}
	for len(data) > 0 {
		op, key, value, used, err := parseRequest(data)
		if err != nil {
			// See Server.serveOne: reply ERR, then hang up. If the write
			// fails, flush has already closed c; closing it again could
			// close a new connection that has since reused the descriptor.
			c.out = append(c.out, protocol.StatusErr)
			if s.flush(l, c) {
				s.closeConn(l, c)
			}
			return
		}
		if used == 0 {
			break // the rest of this request hasn't arrived yet
		}
		c.out = s.answer(c.out, op, key, value)
		data = data[used:]
	}
	// Keep a partial request for the next read. When data points into c.in,
	// append moves it to the front with memmove, which handles the overlap.
	c.in = append(c.in[:0], data...)

	if len(c.out) > 0 {
		s.flush(l, c)
	}
}

// answer runs one request against the store and appends its reply to out.
func (s *EpollServer) answer(out []byte, op byte, key, value []byte) []byte {
	switch op {
	case protocol.OpSet:
		s.store.Set(key, value)
		return append(out, protocol.StatusOK)
	default: // OpGet; parseRequest rejects every other op
		v, ok := s.store.Get(key)
		if !ok {
			return append(out, protocol.StatusNotFound)
		}
		out = append(out, protocol.StatusOK)
		out = binary.BigEndian.AppendUint32(out, uint32(len(v)))
		return append(out, v...)
	}
}

// flush writes c.out. If the kernel takes only part of it, flush asks epoll
// to report when c can take more. It returns false if it closed c.
func (s *EpollServer) flush(l *loop, c *epConn) bool {
	for len(c.out) > 0 {
		n, err := syscall.Write(c.fd, c.out)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			if err == syscall.EAGAIN {
				if !c.waitOut {
					c.waitOut = true
					ev := syscall.EpollEvent{Events: epollIn | epollOut, Fd: int32(c.fd)}
					syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_MOD, c.fd, &ev)
				}
				return true
			}
			s.closeConn(l, c)
			return false
		}
		c.out = c.out[n:]
	}
	c.out = c.out[:0:cap(c.out)]
	if c.waitOut {
		c.waitOut = false
		ev := syscall.EpollEvent{Events: epollIn, Fd: int32(c.fd)}
		syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_MOD, c.fd, &ev)
	}
	return true
}

func (s *EpollServer) closeConn(l *loop, c *epConn) {
	syscall.EpollCtl(l.epfd, syscall.EPOLL_CTL_DEL, c.fd, nil)
	s.conns[c.fd].Store(nil)
	syscall.Close(c.fd)
}

// parseRequest decodes one request from the start of b, in the format of
// protocol.RequestReader. used is 0 if b doesn't hold a whole request yet.
// key and value point into b.
func parseRequest(b []byte) (op byte, key, value []byte, used int, err error) {
	if len(b) == 0 {
		return 0, nil, nil, 0, nil
	}
	op = b[0]
	if op != protocol.OpSet && op != protocol.OpGet {
		return 0, nil, nil, 0, protocol.ErrUnknownOp
	}
	if len(b) < 3 {
		return 0, nil, nil, 0, nil
	}
	keyEnd := 3 + int(binary.BigEndian.Uint16(b[1:3]))
	if len(b) < keyEnd {
		return 0, nil, nil, 0, nil
	}
	key = b[3:keyEnd]
	if op == protocol.OpGet {
		return op, key, nil, keyEnd, nil
	}
	if len(b) < keyEnd+4 {
		return 0, nil, nil, 0, nil
	}
	valLen := binary.BigEndian.Uint32(b[keyEnd : keyEnd+4])
	if valLen > protocol.MaxValueLen {
		return 0, nil, nil, 0, protocol.ErrValueTooLarge
	}
	end := keyEnd + 4 + int(valLen)
	if len(b) < end {
		return 0, nil, nil, 0, nil
	}
	return op, key, b[keyEnd+4 : end], end, nil
}

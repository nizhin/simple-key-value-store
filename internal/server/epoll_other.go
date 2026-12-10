//go:build !linux

package server

import (
	"errors"
	"net"

	"simple-key-value-store/internal/store"
)

// EpollServer is only available on Linux.
type EpollServer struct{}

func NewEpoll(st *store.Store, loops int) (*EpollServer, error) {
	return nil, errors.New("server: the epoll server needs Linux")
}

func (s *EpollServer) Serve(ln net.Listener) error { return nil }
func (s *EpollServer) Close()                      {}

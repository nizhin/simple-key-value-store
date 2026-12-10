package store

import (
	"bytes"
	"hash/maphash"
	"sync"
	"unsafe"
)

// Store is an in-memory map split into shards, each with its own lock, so
// requests only contend when their keys land in the same shard.
type Store struct {
	shards []shard
	mask   uint64 // len(shards)-1 (a power of two)
	seed   maphash.Seed
}

// Values are never modified after Set, so Get can return the stored slice
// and release the lock before the value is sent.
type shard struct {
	mu sync.RWMutex
	m  map[string][]byte
	// Pad to 128 bytes (one cache line on Apple M-series) to avoid false sharing.
	_ [128 - unsafe.Sizeof(sync.RWMutex{}) - unsafe.Sizeof(map[string][]byte(nil))]byte
}

// New returns an empty store with n shards, rounded up to a power of two.
func New(n int) *Store {
	size := 1
	for size < n {
		size *= 2
	}
	s := &Store{
		shards: make([]shard, size),
		mask:   uint64(size - 1),
		seed:   maphash.MakeSeed(),
	}
	for i := range s.shards {
		s.shards[i].m = make(map[string][]byte)
	}
	return s
}

func (s *Store) shardFor(key []byte) *shard {
	return &s.shards[maphash.Bytes(s.seed, key)&s.mask]
}

// Get returns the stored value for key. Callers must not modify it.
func (s *Store) Get(key []byte) ([]byte, bool) {
	sh := s.shardFor(key)
	sh.mu.RLock()
	v, ok := sh.m[string(key)] // no allocation: the compiler optimizes this lookup
	sh.mu.RUnlock()
	return v, ok
}

// Set stores copies of key and value (the caller's buffers get reused).
func (s *Store) Set(key, value []byte) {
	v := bytes.Clone(value) // copy outside the lock
	if v == nil {
		v = []byte{} // an empty value still counts as set
	}
	sh := s.shardFor(key)
	sh.mu.Lock()
	sh.m[string(key)] = v
	sh.mu.Unlock()
}

// Len returns the number of keys in the store.
func (s *Store) Len() int {
	n := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.RLock()
		n += len(sh.m)
		sh.mu.RUnlock()
	}
	return n
}

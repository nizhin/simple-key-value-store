package main

import (
	"bytes"
	"hash/maphash"
	"sync"
	"unsafe"
)

// Store is an in-memory key-value map, safe for concurrent use. Nothing is
// persisted: the assignment allows it, and skipping the disk is what lets a
// request take microseconds instead of milliseconds.
//
// Go maps can't be used from several goroutines at once without a lock, and
// one lock around one map would make every connection wait for it. So the
// keys are split across many shards, each a separate map with its own lock;
// two requests only wait for each other when their keys land in the same shard.
type Store struct {
	shards []shard
	mask   uint64       // len(shards)-1; the length is a power of two, so hash&mask picks a shard
	seed   maphash.Seed // random per process; maphash is Go's fast built-in map hash
}

// shard is one part of the key space.
//
// Stored values are never modified: Set always stores a fresh copy. So Get
// can hand out the stored slice and release the lock before the value is
// written to the network, instead of copying the value while holding the lock.
type shard struct {
	mu sync.RWMutex // many GETs can hold it at once; a SET needs it alone
	m  map[string][]byte

	// Pad each shard to 128 bytes, a full cache line on Apple M-series chips
	// (two lines on most x86 chips). Without padding, 4 shards would share one
	// line, and a core locking one shard would slow down cores using the others
	// as the line bounces between their caches ("false sharing").
	_ [128 - unsafe.Sizeof(sync.RWMutex{}) - unsafe.Sizeof(map[string][]byte(nil))]byte
}

// NewStore returns an empty store with n shards, rounded up to a power of two.
func NewStore(n int) *Store {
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

// Get returns the value stored for key. Callers must not modify the returned
// slice: it is the stored value itself, shared with every other reader.
func (s *Store) Get(key []byte) ([]byte, bool) {
	sh := s.shardFor(key)
	sh.mu.RLock()
	// m[string(key)] in a lookup doesn't allocate: the compiler uses the
	// bytes directly instead of building a string.
	v, ok := sh.m[string(key)]
	sh.mu.RUnlock()
	return v, ok
}

// Set stores a copy of value under a copy of key, replacing any old value.
// Both are copied because the caller's buffers are reused for the next request.
func (s *Store) Set(key, value []byte) {
	v := bytes.Clone(value) // copy before locking, to keep the locked section short
	if v == nil {
		v = []byte{} // keep "set to empty" distinguishable from "never set" (Clone(nil) is nil)
	}
	sh := s.shardFor(key)
	sh.mu.Lock()
	sh.m[string(key)] = v // string(key) copies the key bytes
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

package main

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"
)

func TestStoreGetMissing(t *testing.T) {
	s := NewStore(4)
	if v, ok := s.Get([]byte("nope")); ok || v != nil {
		t.Errorf("Get of a missing key = %q, %v; want nil, false", v, ok)
	}
}

func TestStoreSetGetOverwrite(t *testing.T) {
	s := NewStore(4)
	s.Set([]byte("k"), []byte("v1"))
	if v, ok := s.Get([]byte("k")); !ok || string(v) != "v1" {
		t.Fatalf("Get = %q, %v; want v1, true", v, ok)
	}
	s.Set([]byte("k"), []byte("v2"))
	if v, _ := s.Get([]byte("k")); string(v) != "v2" {
		t.Fatalf("after overwrite Get = %q, want v2", v)
	}
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1", s.Len())
	}
}

// An empty value is a value: the key exists.
func TestStoreEmptyValue(t *testing.T) {
	s := NewStore(4)
	s.Set([]byte("k"), nil)
	if v, ok := s.Get([]byte("k")); !ok || len(v) != 0 {
		t.Errorf("Get = %q, %v; want empty, true", v, ok)
	}
}

// The server reuses its read buffer for the next request, so Set must copy
// both the key and the value.
func TestStoreSetCopies(t *testing.T) {
	s := NewStore(4)
	key, value := []byte("key"), []byte("value")
	s.Set(key, value)
	copy(key, "XXX")
	copy(value, "XXXXX")
	if v, ok := s.Get([]byte("key")); !ok || string(v) != "value" {
		t.Errorf("after the caller reused its buffers Get = %q, %v; want value, true", v, ok)
	}
}

func TestStoreShardCountIsPowerOfTwo(t *testing.T) {
	for n, want := range map[int]int{0: 1, 1: 1, 3: 4, 256: 256, 257: 512} {
		if got := len(NewStore(n).shards); got != want {
			t.Errorf("NewStore(%d) has %d shards, want %d", n, got, want)
		}
	}
}

// Each shard fills exactly one 128-byte cache line (see the padding comment).
func TestShardSize(t *testing.T) {
	if size := unsafe.Sizeof(shard{}); size != 128 {
		t.Errorf("shard is %d bytes, want 128", size)
	}
}

// Keys spread over all shards, so no single lock gets most of the traffic.
func TestStoreSpreadsKeys(t *testing.T) {
	s := NewStore(256)
	const keys = 100_000
	for i := range keys {
		s.Set([]byte(fmt.Sprintf("key_%d", i)), nil)
	}
	avg := keys / len(s.shards)
	for i := range s.shards {
		if n := len(s.shards[i].m); n < avg/2 || n > avg*2 {
			t.Errorf("shard %d has %d keys; average is %d", i, n, avg)
		}
	}
}

// Many goroutines reading and writing at once. Run with -race to check the
// locking; also checks that no write is lost.
func TestStoreConcurrent(t *testing.T) {
	s := NewStore(8) // few shards, so goroutines collide often
	const workers, perWorker = 16, 2000
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range perWorker {
				key := []byte(fmt.Sprintf("w%d_k%d", w, i))
				s.Set(key, key)
				if v, ok := s.Get(key); !ok || string(v) != string(key) {
					t.Errorf("Get(%s) = %q, %v", key, v, ok)
					return
				}
				s.Get([]byte("shared")) // read a key other workers write
				s.Set([]byte("shared"), key)
			}
		})
	}
	wg.Wait()
	if got, want := s.Len(), workers*perWorker+1; got != want {
		t.Errorf("Len = %d, want %d", got, want)
	}
}

func BenchmarkStoreGet(b *testing.B) {
	s := NewStore(256)
	key := []byte("key_12345")
	s.Set(key, []byte("value_12345"))
	b.ReportAllocs()
	for b.Loop() {
		s.Get(key)
	}
}

func BenchmarkStoreSet(b *testing.B) {
	s := NewStore(256)
	key, value := []byte("key_12345"), []byte("value_12345")
	b.ReportAllocs()
	for b.Loop() {
		s.Set(key, value)
	}
}

// Parallel benchmarks use every core, each goroutine on its own keys.
func BenchmarkStoreGetParallel(b *testing.B) { benchStoreParallel(b, false) }
func BenchmarkStoreSetParallel(b *testing.B) { benchStoreParallel(b, true) }

func benchStoreParallel(b *testing.B, set bool) {
	s := NewStore(256)
	keys := make([][]byte, 1024)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("key_%d", i))
		s.Set(keys[i], keys[i])
	}
	var next atomic.Int64
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		// Start each goroutine at a different place in the key list. If all
		// started at 0 they would walk the keys in lockstep and always hit the
		// same shard, measuring lock contention that real clients don't cause.
		i := int(next.Add(1)) * 97
		for pb.Next() {
			k := keys[i%len(keys)]
			if set {
				s.Set(k, k)
			} else {
				s.Get(k)
			}
			i++
		}
	})
}

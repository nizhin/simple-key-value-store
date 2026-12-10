package ring

import (
	"strconv"
	"testing"
)

// hashBytes must agree with hashKey exactly, or the client would route keys
// differently from the ring.
func TestHashBytesMatchesHashKey(t *testing.T) {
	keys := []string{"", "a", "key_0", "key_123456789", "127.0.0.1:7001#149", "\x00\xff"}
	for i := 0; i < 1000; i++ {
		keys = append(keys, "key_"+strconv.Itoa(i))
	}
	for _, k := range keys {
		if got, want := hashBytes([]byte(k)), hashKey(k); got != want {
			t.Fatalf("hashBytes(%q) = %x, hashKey = %x", k, got, want)
		}
	}
}

// A Table sends every key to the same node as Ring.Get.
func TestTableMatchesRing(t *testing.T) {
	nodes := []string{"10.0.0.1:7001", "10.0.0.2:7001", "10.0.0.3:7001"}
	r := newTestRing(150, nodes...)
	table := r.Table(nodes)
	for i := 0; i < 100_000; i++ {
		key := "key_" + strconv.Itoa(i)
		if got, want := nodes[table.Owner([]byte(key))], r.Get(key); got != want {
			t.Fatalf("%s: Table says %s, Ring says %s", key, got, want)
		}
	}
}

func TestTableOwnerDoesNotAllocate(t *testing.T) {
	nodes := []string{"a", "b", "c"}
	table := newTestRing(150, nodes...).Table(nodes)
	key := []byte("key_12345")
	if allocs := testing.AllocsPerRun(1000, func() { table.Owner(key) }); allocs != 0 {
		t.Errorf("Owner allocates %.1f times per call, want 0", allocs)
	}
}

func BenchmarkTableOwner(b *testing.B) {
	nodes := []string{"a", "b", "c"}
	table := newTestRing(150, nodes...).Table(nodes)
	key := []byte("key_12345")
	for b.Loop() {
		table.Owner(key)
	}
}

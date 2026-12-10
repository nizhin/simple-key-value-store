package ring

import "slices"

// Table is a frozen, read-only copy of a Ring for the benchmark's hot path.
//
// Ring.Get takes a lock and allocates (it hashes a string through the
// hash.Hash interface), which is fine for occasional lookups but not once per
// request from thousands of goroutines: they would all contend on one lock.
// A Table never changes after it's built, so lookups need no lock, and it
// hashes the key bytes directly, so they allocate nothing.
type Table struct {
	hashes []uint64 // sorted positions on the ring (same as Ring.hashes)
	owners []int    // owners[i]: index into the node list of the node at hashes[i]
}

// Table returns a lookup table for the ring's current contents. Owner returns
// positions in nodes, which must list every node on the ring.
func (r *Ring) Table(nodes []string) *Table {
	r.mu.RLock()
	defer r.mu.RUnlock()
	index := make(map[string]int, len(nodes))
	for i, n := range nodes {
		index[n] = i
	}
	t := &Table{hashes: slices.Clone(r.hashes), owners: make([]int, len(r.hashes))}
	for i, h := range t.hashes {
		t.owners[i] = index[r.owners[h]]
	}
	return t
}

// Owner returns the index (in the node list given to Ring.Table) of the node
// that owns key: the same node Ring.Get would return.
func (t *Table) Owner(key []byte) int {
	i, _ := slices.BinarySearch(t.hashes, hashBytes(key)) // first position >= the key's hash
	if i == len(t.hashes) {
		i = 0 // past the last position: wrap around to the first
	}
	return t.owners[i]
}

// hashBytes computes the same hash as hashKey (FNV-1a 64-bit, then the
// MurmurHash3 fmix64 finalizer) without allocating.
func hashBytes(b []byte) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	x := uint64(offset64)
	for _, c := range b {
		x ^= uint64(c)
		x *= prime64
	}
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	x ^= x >> 33
	return x
}

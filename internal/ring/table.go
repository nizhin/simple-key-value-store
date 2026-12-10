package ring

import "slices"

// Table is a read-only snapshot of a Ring for the benchmark's hot path:
// lookups take no lock and allocate nothing, unlike Ring.Get.
type Table struct {
	hashes []uint64 // sorted ring positions
	owners []int    // owners[i]: index into the node list of the node at hashes[i]
}

// Table returns a snapshot of the ring. nodes must list every node on it;
// Owner returns indexes into nodes.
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

// Owner returns the index of the node that owns key (same answer as Ring.Get).
func (t *Table) Owner(key []byte) int {
	i, _ := slices.BinarySearch(t.hashes, hashBytes(key))
	if i == len(t.hashes) {
		i = 0
	}
	return t.owners[i]
}

// hashBytes is hashKey (FNV-1a 64 + fmix64) on bytes, without allocating.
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

package bench

import (
	"math"
	"math/bits"
	"time"
)

// Histogram records latencies in fixed memory, with no allocation per sample.
//
// A time-based run can't know in advance how many requests it will make, and
// storing every latency could take hundreds of MB at millions of requests per
// second. Instead, each latency increments the count of the bucket it falls
// in. Buckets are log-linear (like HdrHistogram): every power of two of
// nanoseconds is split into 32 equal buckets, so a bucket is never wider than
// 1/32 of the values in it, and any percentile is accurate to within ~1.6%.
// The mean is exact: it comes from the running sum, not the buckets.
type Histogram struct {
	counts [numBuckets]uint64
	n      uint64 // samples recorded
	sum    uint64 // their total, in nanoseconds
	max    uint64 // the largest sample, in nanoseconds
}

const (
	subBucketBits = 5
	subBuckets    = 1 << subBucketBits // 32 buckets per power of two
	// Values up to 2^36 ns (~69 s) get their own bucket; anything slower is
	// counted in the last one. Keeps the histogram at 8 KB per worker.
	maxValueBits = 36
	numBuckets   = (maxValueBits - subBucketBits + 1) * subBuckets
)

// bucketOf maps a value to its bucket. Values below 32 get one bucket each;
// above that, the top 6 bits of the value pick the bucket.
func bucketOf(v uint64) int {
	if v < subBuckets {
		return int(v)
	}
	shift := bits.Len64(v) - subBucketBits - 1 // v>>shift is in [32, 63]
	b := (shift+1)*subBuckets + int(v>>shift) - subBuckets
	return min(b, numBuckets-1)
}

// bucketMid returns the middle of bucket b's range, the value reported for
// every sample counted in it.
func bucketMid(b int) uint64 {
	if b < subBuckets {
		return uint64(b)
	}
	shift := b/subBuckets - 1
	lower := uint64(b%subBuckets+subBuckets) << shift
	return lower + (uint64(1)<<shift)/2
}

// Record adds one latency.
func (h *Histogram) Record(d time.Duration) {
	v := uint64(max(d, 0))
	h.counts[bucketOf(v)]++
	h.n++
	h.sum += v
	h.max = max(h.max, v)
}

// Merge adds every sample of o to h.
func (h *Histogram) Merge(o *Histogram) {
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.n += o.n
	h.sum += o.sum
	h.max = max(h.max, o.max)
}

// Count returns the number of samples recorded.
func (h *Histogram) Count() uint64 { return h.n }

// Mean returns the exact average of the samples.
func (h *Histogram) Mean() time.Duration {
	if h.n == 0 {
		return 0
	}
	return time.Duration(h.sum / h.n)
}

// Percentile returns the latency that a fraction q (0 < q ≤ 1) of samples
// stayed at or below (nearest rank), to within ~1.6%.
func (h *Histogram) Percentile(q float64) time.Duration {
	if h.n == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(h.n)))
	rank = min(max(rank, 1), h.n)
	var seen uint64
	for b, c := range h.counts {
		seen += c
		if seen >= rank {
			// Never report more than the slowest sample actually seen.
			return time.Duration(min(bucketMid(b), h.max))
		}
	}
	return time.Duration(h.max)
}

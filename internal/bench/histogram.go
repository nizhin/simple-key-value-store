package bench

import (
	"math"
	"math/bits"
	"time"
)

// Histogram records latencies in fixed memory with no allocation per sample.
// Buckets are log-linear (32 per power of two), so percentiles are accurate
// to ~1.6%; the mean is exact.
type Histogram struct {
	counts [numBuckets]uint64
	n      uint64
	sum    uint64 // nanoseconds
	max    uint64 // nanoseconds
}

const (
	subBucketBits = 5
	subBuckets    = 1 << subBucketBits
	maxValueBits  = 36 // ~69 s; slower samples go in the last bucket
	numBuckets    = (maxValueBits - subBucketBits + 1) * subBuckets
)

func bucketOf(v uint64) int {
	if v < subBuckets {
		return int(v)
	}
	shift := bits.Len64(v) - subBucketBits - 1
	b := (shift+1)*subBuckets + int(v>>shift) - subBuckets
	return min(b, numBuckets-1)
}

// bucketMid returns the middle of bucket b's range.
func bucketMid(b int) uint64 {
	if b < subBuckets {
		return uint64(b)
	}
	shift := b/subBuckets - 1
	lower := uint64(b%subBuckets+subBuckets) << shift
	return lower + (uint64(1)<<shift)/2
}

func (h *Histogram) Record(d time.Duration) {
	v := uint64(max(d, 0))
	h.counts[bucketOf(v)]++
	h.n++
	h.sum += v
	h.max = max(h.max, v)
}

func (h *Histogram) Merge(o *Histogram) {
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.n += o.n
	h.sum += o.sum
	h.max = max(h.max, o.max)
}

func (h *Histogram) Count() uint64 { return h.n }

func (h *Histogram) Mean() time.Duration {
	if h.n == 0 {
		return 0
	}
	return time.Duration(h.sum / h.n)
}

// Percentile returns the nearest-rank q-quantile (0 < q ≤ 1).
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
			return time.Duration(min(bucketMid(b), h.max))
		}
	}
	return time.Duration(h.max)
}

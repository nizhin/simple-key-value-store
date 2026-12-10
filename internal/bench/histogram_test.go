package bench

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// Buckets are contiguous and in order: every value lands in a bucket at or
// after the previous value's, and each bucket's midpoint maps back to it.
func TestBucketsAreContiguous(t *testing.T) {
	prev := 0
	for v := uint64(0); v < 1<<20; v++ {
		b := bucketOf(v)
		if b != prev && b != prev+1 {
			t.Fatalf("value %d is in bucket %d, previous value in %d", v, b, prev)
		}
		prev = b
	}
	for b := 0; b < numBuckets; b++ {
		if got := bucketOf(bucketMid(b)); got != b {
			t.Fatalf("midpoint of bucket %d (%d) maps to bucket %d", b, bucketMid(b), got)
		}
	}
	if bucketOf(math.MaxUint64) != numBuckets-1 {
		t.Error("huge values must land in the last bucket")
	}
}

// Percentiles from the histogram are within 2% of the exact ones, and the
// mean is exact.
func TestHistogramAccuracy(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	var h Histogram
	var samples []time.Duration
	var sum time.Duration
	for range 200_000 {
		// Spread like real latencies: mostly 50-500 µs with a long tail.
		d := time.Duration(50_000 * math.Exp(rng.NormFloat64()*0.8))
		h.Record(d)
		samples = append(samples, d)
		sum += d
	}
	slices.Sort(samples)

	if got, want := h.Mean(), sum/time.Duration(len(samples)); got != want {
		t.Errorf("Mean = %v, want exactly %v", got, want)
	}
	for _, q := range []float64{0.01, 0.5, 0.9, 0.99, 0.999, 1} {
		exact := samples[int(math.Ceil(q*float64(len(samples))))-1]
		got := h.Percentile(q)
		if diff := math.Abs(float64(got-exact)) / float64(exact); diff > 0.02 {
			t.Errorf("p%v = %v, exact %v (off by %.1f%%)", q*100, got, exact, 100*diff)
		}
	}
}

func TestHistogramMergeAndEmpty(t *testing.T) {
	var a, b, empty Histogram
	if empty.Mean() != 0 || empty.Percentile(0.5) != 0 {
		t.Error("empty histogram must report 0")
	}
	for i := 1; i <= 100; i++ {
		a.Record(time.Duration(i))
		b.Record(time.Duration(i + 100))
	}
	a.Merge(&b)
	if a.Count() != 200 || a.Mean() != 100 || a.Percentile(1) != 200 {
		t.Errorf("merged: count %d, mean %v, max %v; want 200, 100ns, 200ns", a.Count(), a.Mean(), a.Percentile(1))
	}
}

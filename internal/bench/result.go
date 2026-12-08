package bench

import (
	"math"
	"slices"
	"time"
)

// Result holds the measurements of one run.
type Result struct {
	Config Config
	Set    Phase
	Get    Phase
	Total  Phase // both phases together
}

// Phase holds the measurements of one phase (or of several combined).
type Phase struct {
	Name       string
	Ops        int             // requests sent, successful or not
	Errors     int             // requests that failed (I/O error, wrong status or wrong value)
	Elapsed    time.Duration   // wall time from the start signal until the last worker finished
	Latencies  []time.Duration // one per successful request, sorted
	PerNode    []int           // requests sent to each node, in Config.Nodes order
	FirstError string          // description of the first failure, if any
}

// Throughput is successful requests per second. Failed requests don't count.
func (p *Phase) Throughput() float64 {
	if p.Elapsed <= 0 {
		return 0
	}
	return float64(p.Ops-p.Errors) / p.Elapsed.Seconds()
}

// ErrorRate is the percentage of requests that failed.
func (p *Phase) ErrorRate() float64 {
	if p.Ops == 0 {
		return 0
	}
	return 100 * float64(p.Errors) / float64(p.Ops)
}

// AvgLatency is the mean latency of the successful requests.
func (p *Phase) AvgLatency() time.Duration {
	if len(p.Latencies) == 0 {
		return 0
	}
	var sum time.Duration
	for _, l := range p.Latencies {
		sum += l
	}
	return sum / time.Duration(len(p.Latencies))
}

// Percentile returns the latency that q (0 < q ≤ 1) of successful requests
// stayed at or below, using the nearest-rank method.
func (p *Phase) Percentile(q float64) time.Duration {
	n := len(p.Latencies)
	if n == 0 {
		return 0
	}
	rank := int(math.Ceil(q*float64(n))) - 1
	return p.Latencies[min(max(rank, 0), n-1)]
}

func (p *Phase) sortLatencies() { slices.Sort(p.Latencies) }

// combine merges phases that ran one after the other.
func combine(name string, phases ...Phase) Phase {
	out := Phase{Name: name}
	for _, p := range phases {
		out.Ops += p.Ops
		out.Errors += p.Errors
		out.Elapsed += p.Elapsed
		out.Latencies = append(out.Latencies, p.Latencies...)
		if out.FirstError == "" {
			out.FirstError = p.FirstError
		}
		if out.PerNode == nil {
			out.PerNode = make([]int, len(p.PerNode))
		}
		for i, n := range p.PerNode {
			out.PerNode[i] += n
		}
	}
	out.sortLatencies()
	return out
}

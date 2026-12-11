package bench

import "time"

// Result holds the measurements of one run.
type Result struct {
	Config Config
	Set    Phase
	Get    Phase
	Total  Phase
}

// Phase holds the measurements of one phase, or of several combined.
type Phase struct {
	Name       string
	Ops        int           // requests sent
	Errors     int           // failed requests (I/O error, wrong status or wrong value)
	Elapsed    time.Duration // until the last worker finished
	OK         int           // successful requests
	LatencySum time.Duration // total latency of the successful requests
	PerNode    []int         // requests per node, in Config.Nodes order
	FirstError string
}

// Throughput is successful requests per second.
func (p *Phase) Throughput() float64 {
	if p.Elapsed <= 0 {
		return 0
	}
	return float64(p.OK) / p.Elapsed.Seconds()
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
	if p.OK == 0 {
		return 0
	}
	return p.LatencySum / time.Duration(p.OK)
}

// combine merges phases that ran one after the other.
func combine(name string, phases ...Phase) Phase {
	out := Phase{Name: name}
	for _, p := range phases {
		out.Ops += p.Ops
		out.Errors += p.Errors
		out.Elapsed += p.Elapsed
		out.OK += p.OK
		out.LatencySum += p.LatencySum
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
	return out
}

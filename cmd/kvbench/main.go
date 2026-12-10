// Command kvbench benchmarks a KV cluster: it sends SET then GET requests to
// every node, verifies each reply, and reports throughput, latency and errors.
//
// It replaces the provided benchmark.py (kept with its bugs fixed in
// baseline/). Each worker keeps exactly one request in flight; -conns sets how
// many workers run at once. Keys are routed to nodes by consistent hashing on
// the client, so no request goes through a router.
//
//	kvbench -nodes host1:7001,host2:7001,host3:7001
//	kvbench -nodes ... -sweep 1,8,32,128,512 -duration 5s -csv sweep.csv
package main

import (
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"simple-key-value-store/internal/bench"
)

func main() {
	nodes := flag.String("nodes", "127.0.0.1:7001,127.0.0.1:7002,127.0.0.1:7003", "comma-separated node addresses (host:port)")
	// 768: the start of the throughput plateau on the lab machines (Ryzen 7950X,
	// 10 Gb/s): within 0.2% of the peak (~1.47M ops/s) at 8% lower latency
	// than the peak at 832. See results/leaderboard_log.md.
	conns := flag.Int("conns", 768, "concurrent connections (workers), each with one request in flight")
	duration := flag.Duration("duration", 10*time.Second, "length of each phase (SET, then GET)")
	valueSize := flag.Int("value-size", 0, `pad values to this many bytes (0: "value_<i>", like the original script)`)
	timeout := flag.Duration("timeout", 10*time.Second, "fail a request still unanswered this long after its phase ends")
	sweep := flag.String("sweep", "", "comma-separated connection counts to run one after another (overrides -conns)")
	csvPath := flag.String("csv", "", "append one row per phase to this CSV file")
	flag.Parse()

	connCounts := []int{*conns}
	if *sweep != "" {
		var err error
		if connCounts, err = parseInts(*sweep); err != nil {
			fatal(fmt.Errorf("-sweep: %w", err))
		}
	}
	cfg := bench.Config{
		Nodes:     splitList(*nodes),
		Duration:  *duration,
		ValueSize: *valueSize,
		Timeout:   *timeout,
	}

	fmt.Printf("kvbench: %d nodes (%s), %v per phase (SET, then GET), 1 request in flight per connection\n\n",
		len(cfg.Nodes), strings.Join(cfg.Nodes, ", "), cfg.Duration)
	// Fixed-width columns, so rows from runs that finish at different times line up.
	const row = "%-5s  %6s  %11s  %7s  %9s  %18s  %8s  %8s  %8s  %10s\n"
	fmt.Printf(row, "phase", "conns", "ops", "errors", "time (s)", "throughput (ops/s)", "avg (ms)", "p50 (ms)", "p99 (ms)", "p99.9 (ms)")

	failed := false
	var last *bench.Result
	for _, n := range connCounts {
		cfg.Conns = n
		res, err := bench.Run(cfg)
		if err != nil {
			fatal(err)
		}
		last = res
		for _, p := range []*bench.Phase{&res.Set, &res.Get, &res.Total} {
			fmt.Printf(row, p.Name, strconv.Itoa(n), commas(int64(p.Ops)), strconv.Itoa(p.Errors),
				fmt.Sprintf("%.3f", p.Elapsed.Seconds()), commas(int64(p.Throughput())),
				fmt.Sprintf("%.3f", ms(p.AvgLatency())), fmt.Sprintf("%.3f", ms(p.Percentile(0.50))),
				fmt.Sprintf("%.3f", ms(p.Percentile(0.99))), fmt.Sprintf("%.3f", ms(p.Percentile(0.999))))
			if p.Errors > 0 && p.Name != "TOTAL" {
				failed = true
			}
		}
		if *csvPath != "" {
			if err := appendCSV(*csvPath, res); err != nil {
				fatal(err)
			}
		}
	}

	// Summary of the last run: error rate and how the keys were split.
	t := &last.Total
	fmt.Printf("\nError rate: %.4f%% (%d of %s requests)\n", t.ErrorRate(), t.Errors, commas(int64(t.Ops)))
	fmt.Print("Requests per node:")
	for i, addr := range cfg.Nodes {
		fmt.Printf("  %s %.1f%%", addr, 100*float64(t.PerNode[i])/float64(t.Ops))
	}
	fmt.Println()
	if failed {
		for _, p := range []*bench.Phase{&last.Set, &last.Get} {
			if p.FirstError != "" {
				fmt.Printf("First %s error: %s\n", p.Name, p.FirstError)
			}
		}
		os.Exit(1)
	}
}

// appendCSV appends one row per phase, writing a header if the file is new.
func appendCSV(path string, res *bench.Result) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if info.Size() == 0 {
		w.Write([]string{"time", "nodes", "conns", "value_size", "duration_s", "phase", "ops", "errors", "elapsed_s",
			"throughput_ops_s", "avg_ms", "p50_ms", "p99_ms", "p999_ms"})
	}
	now := time.Now().Format(time.RFC3339)
	for _, p := range []*bench.Phase{&res.Set, &res.Get, &res.Total} {
		w.Write([]string{now, strings.Join(res.Config.Nodes, " "), strconv.Itoa(res.Config.Conns),
			strconv.Itoa(res.Config.ValueSize), fmt.Sprintf("%g", res.Config.Duration.Seconds()), p.Name, strconv.Itoa(p.Ops), strconv.Itoa(p.Errors),
			fmt.Sprintf("%.4f", p.Elapsed.Seconds()), fmt.Sprintf("%.0f", p.Throughput()),
			fmt.Sprintf("%.4f", ms(p.AvgLatency())), fmt.Sprintf("%.4f", ms(p.Percentile(0.50))),
			fmt.Sprintf("%.4f", ms(p.Percentile(0.99))), fmt.Sprintf("%.4f", ms(p.Percentile(0.999)))})
	}
	w.Flush()
	return w.Error()
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// commas formats 1234567 as "1,234,567".
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func parseInts(s string) ([]int, error) {
	var out []int
	for _, part := range splitList(s) {
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("%q is not a positive integer", part)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, errors.New("empty list")
	}
	return out, nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "kvbench:", err)
	os.Exit(2)
}

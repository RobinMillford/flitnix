package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"testing"
)

type perfBaseline struct {
	GeneratedAt string       `json:"generated_at"`
	GitCommit   string       `json:"git_commit"`
	Description string       `json:"description"`
	Caveat      string       `json:"caveat"`
	Metrics     []PerfMetric `json:"metrics"`
}

func loadPerfBaseline(t *testing.T) perfBaseline {
	t.Helper()
	b, err := os.ReadFile("perf_baseline.json")
	if err != nil {
		t.Fatalf("read committed performance baseline: %v", err)
	}
	var base perfBaseline
	if err := json.Unmarshal(b, &base); err != nil {
		t.Fatalf("decode performance baseline: %v", err)
	}
	if base.GitCommit == "" || len(base.Metrics) == 0 {
		t.Fatal("performance baseline is missing commit metadata or metrics")
	}
	return base
}

func TestPerformanceBaselineIntegrity(t *testing.T) {
	base := loadPerfBaseline(t)
	seen := make(map[string]bool)
	for _, m := range base.Metrics {
		key := m.Scenario + "/" + m.Direction
		if seen[key] {
			t.Errorf("duplicate baseline scenario %q", key)
		}
		seen[key] = true
		if !m.IntegrityPass {
			t.Errorf("baseline scenario %q did not pass integrity verification", key)
		}
		if m.DurationMs <= 0 || m.ThroughputMBs <= 0 || m.TotalBytes <= 0 {
			t.Errorf("baseline scenario %q has invalid measurements", key)
		}
	}
}

// TestPerformanceCompareBaseline reports deltas against the committed baseline.
// Set FLITNIX_PERF_OUT to a JSON file produced by TestPhase5PerformanceComparison.
// It deliberately does not fail on slowdowns: loopback microbenchmarks are
// noisy, and the purpose is a reproducible, honest comparison rather than a
// gate. Integrity failures or missing scenarios do fail.
func TestPerformanceCompareBaseline(t *testing.T) {
	out := os.Getenv("FLITNIX_PERF_OUT")
	if out == "" {
		t.Skip("set FLITNIX_PERF_OUT to a results JSON to compare against the baseline")
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read current results: %v", err)
	}
	var current []PerfMetric
	if err := json.Unmarshal(b, &current); err != nil {
		t.Fatalf("decode current results: %v", err)
	}
	base := loadPerfBaseline(t)
	prev := make(map[string]PerfMetric, len(base.Metrics))
	for _, m := range base.Metrics {
		prev[m.Scenario+"/"+m.Direction] = m
	}

	keys := make([]string, 0, len(current))
	byKey := make(map[string]PerfMetric, len(current))
	for _, m := range current {
		key := m.Scenario + "/" + m.Direction
		if !m.IntegrityPass {
			t.Errorf("current scenario %q failed integrity verification", key)
		}
		if _, ok := prev[key]; !ok {
			t.Errorf("current scenario %q is missing from the committed baseline", key)
		}
		byKey[key] = m
		keys = append(keys, key)
	}
	sort.Strings(keys)

	fmt.Printf("Baseline: %s (commit %s)\n", base.GeneratedAt, base.GitCommit[:8])
	fmt.Printf("%-34s | %12s | %12s | %8s\n", "Scenario", "Baseline MB/s", "Current MB/s", "Delta")
	fmt.Println("------------------------------------------------------------------------------")
	for _, key := range keys {
		cur := byKey[key]
		old := prev[key]
		delta := 0.0
		if old.ThroughputMBs > 0 {
			delta = (cur.ThroughputMBs - old.ThroughputMBs) / old.ThroughputMBs * 100
		}
		fmt.Printf("%-34s | %12.2f | %12.2f | %+7.1f%%\n", key, old.ThroughputMBs, cur.ThroughputMBs, delta)
	}
	fmt.Println("Note:", base.Caveat)
}

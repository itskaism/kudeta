// SPDX-License-Identifier: AGPL-3.0-or-later
// Lightweight Prometheus-compatible duration histograms for LLM calls and
// tool executions partitioned by bounded agent role and outcome status.

package agent

import (
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	llmDurationBuckets  = []float64{0.25, 0.5, 1, 2.5, 5, 10, 20, 40, 80, 160}
	toolDurationBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 60}
)

type histSeriesKey struct {
	role   string
	status string
}

type histSeries struct {
	buckets []uint64
	count   uint64
	sum     float64
}

// DurationHistogramSeries is an immutable snapshot of one Prometheus histogram
// series (role + status) with cumulative bucket counts.
type DurationHistogramSeries struct {
	Role    string
	Status  string
	Bounds  []float64
	Buckets []uint64 // cumulative counts aligned 1:1 with Bounds
	Count   uint64
	Sum     float64
}

// DurationHistogramSnapshot holds snapshots for both LLM and tool duration
// histograms in stable label order.
type DurationHistogramSnapshot struct {
	LLM  []DurationHistogramSeries
	Tool []DurationHistogramSeries
}

type durationHistogramStore struct {
	mu     sync.Mutex
	bounds []float64
	series map[histSeriesKey]*histSeries
}

func newDurationHistogramStore(bounds []float64) *durationHistogramStore {
	cp := append([]float64(nil), bounds...)
	return &durationHistogramStore{
		bounds: cp,
		series: make(map[histSeriesKey]*histSeries),
	}
}

func (s *durationHistogramStore) observe(role string, d time.Duration, failed bool) {
	sec := d.Seconds()
	if sec < 0 {
		sec = 0
	}
	status := "ok"
	if failed {
		status = "error"
	}
	key := histSeriesKey{role: normalizeMetricRole(role), status: status}

	s.mu.Lock()
	defer s.mu.Unlock()
	ser := s.series[key]
	if ser == nil {
		ser = &histSeries{buckets: make([]uint64, len(s.bounds))}
		s.series[key] = ser
	}
	for i, bound := range s.bounds {
		if sec <= bound {
			ser.buckets[i]++
		}
	}
	ser.count++
	ser.sum += sec
}

func (s *durationHistogramStore) snapshot() []DurationHistogramSeries {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.series) == 0 {
		return nil
	}
	keys := make([]histSeriesKey, 0, len(s.series))
	for k := range s.series {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].role != keys[j].role {
			return keys[i].role < keys[j].role
		}
		return keys[i].status < keys[j].status
	})
	out := make([]DurationHistogramSeries, 0, len(keys))
	for _, k := range keys {
		ser := s.series[k]
		out = append(out, DurationHistogramSeries{
			Role:    k.role,
			Status:  k.status,
			Bounds:  append([]float64(nil), s.bounds...),
			Buckets: append([]uint64(nil), ser.buckets...),
			Count:   ser.count,
			Sum:     ser.sum,
		})
	}
	return out
}

func (s *durationHistogramStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.series = make(map[histSeriesKey]*histSeries)
}

var (
	llmDurationMetrics  = newDurationHistogramStore(llmDurationBuckets)
	toolDurationMetrics = newDurationHistogramStore(toolDurationBuckets)
)

// normalizeMetricRole maps arbitrary agent keys into a strictly bounded label
// set so custom worker names cannot cause Prometheus cardinality explosion.
func normalizeMetricRole(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	if r == "" {
		return "unknown"
	}
	if strings.HasPrefix(r, "worker:") {
		return "worker"
	}
	switch r {
	case "planner", "worker", "mainagent", "goals", "retester", "reporter", "compactor", "pentest", "auto", "assistant":
		return r
	default:
		return "custom"
	}
}

// ObserveLLMCall records one LLM turn latency in the Prometheus histogram.
func ObserveLLMCall(role string, d time.Duration, failed bool) {
	llmDurationMetrics.observe(role, d, failed)
}

// ObserveToolExec records one tool invocation latency in the Prometheus histogram.
func ObserveToolExec(role string, d time.Duration, failed bool) {
	toolDurationMetrics.observe(role, d, failed)
}

// SnapshotDurationHistograms returns sorted immutable copies of LLM and tool
// duration histograms for Prometheus exposition.
func SnapshotDurationHistograms() DurationHistogramSnapshot {
	return DurationHistogramSnapshot{
		LLM:  llmDurationMetrics.snapshot(),
		Tool: toolDurationMetrics.snapshot(),
	}
}

// ResetDurationHistograms clears accumulated histogram series (for tests).
func ResetDurationHistograms() {
	llmDurationMetrics.reset()
	toolDurationMetrics.reset()
}

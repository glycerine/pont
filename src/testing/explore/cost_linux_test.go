// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

func TestCostRetention(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		readyPair()
		x := uint64(1)
		for range 2000000 {
			x = x*33 + 17
		}
		Always("prefix computed", x != 0)
		Boundary()
		readyPair()
		reordered()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	base, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	candidates := prices(base, c.box)
	q := campaignTrial{overrides: []Override{{Index: 1, Kind: Select, Pick: 1}}}
	pending := []campaignTrial{q, q, q}
	for _, tc := range []struct {
		budget, overhead   int64
		evictions, resumes int
	}{
		{0, 1, 0, 0}, {1 << 20, 1 << 60, 0, 0}, {1, 1, 1, 0}, {1 << 20, 1, 0, 3},
	} {
		p := retention{stats: new(costStats), base: base, candidates: slices.Clone(candidates), overhead: tc.overhead, budgetKiB: tc.budget}
		var results []Result
		for i, q := range pending {
			if err := p.prepare(c, q, pending[i+1:]); err != nil {
				t.Fatal(err)
			}
			if c.cache != nil {
				p.stats.Resumes++
			}
			r, err := c.RunChoices(q.plan, q.overrides)
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, r)
		}
		if err := c.release(); err != nil {
			t.Fatal(err)
		}
		if p.stats.BudgetEvictions != tc.evictions || p.stats.Resumes != tc.resumes {
			t.Fatalf("%+v: %+v", tc, p.stats)
		}
		for _, r := range results {
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Exercise whole campaigns with a resident inherited heap. Dirtying every
// page models a COW-heavy prefix. The same intervention queue runs in both
// modes. Each repetition includes snapshot creation, GC and teardown.
func BenchmarkCostCampaign(b *testing.B) {
	for _, mib := range []int{1, 32} {
		for _, dirty := range []bool{false, true} {
			for _, budget := range []int{0, 65536} {
				b.Run(fmt.Sprintf("MiB=%d/dirty=%t/budgetKiB=%d", mib, dirty, budget), func(b *testing.B) {
					b.Setenv("PONT_CONTROL_DIR", b.TempDir())
					b.Setenv("PONT_TRIALS", "24")
					b.Setenv("PONT_OPERATION", "campaign")
					b.Setenv("PONT_POLICY", "fifo")
					b.Setenv("PONT_CHECKPOINT_KIB", strconv.Itoa(budget))
					var resumes, private, faults, concurrent, controller int64
					for b.Loop() {
						runtime.ResetDsimSeed(42)
						heap := make([]byte, mib<<20)
						for i := 0; i < len(heap); i += 4096 {
							heap[i] = 1
						}
						c, err := Freeze(func() {
							if dirty {
								for i := 0; i < len(heap); i += 4096 {
									heap[i]++
								}
								runtime.GC()
							}
							Boundary()
							for range 6 {
								reordered()
							}
							runtime.KeepAlive(heap)
						})
						if err != nil {
							b.Fatal(err)
						}
						_, err = c.Control(42, "heap")
						if e := c.Close(); e != nil {
							b.Fatal(e)
						}
						if err != nil {
							b.Fatal(err)
						}
						data, err := os.ReadFile(os.Getenv("PONT_CONTROL_DIR") + "/stats")
						if err != nil {
							b.Fatal(err)
						}
						var stats costStats
						if err = json.Unmarshal(data, &stats); err != nil {
							b.Fatal(err)
						}
						if stats.Trials != 24 || stats.DistinctFailures != 0 {
							b.Fatal(stats)
						}
						resumes += int64(stats.Resumes)
						private = max(private, stats.PeakPrivateDirtyKiB)
						faults += stats.MinorFaults
						controller = max(controller, stats.PeakControllerKiB)
						concurrent = max(concurrent, stats.PeakConcurrentKiB)
					}
					b.ReportMetric(float64(resumes)/float64(b.N), "resumes/op")
					b.ReportMetric(float64(private), "max-retained-dirty-KiB")
					b.ReportMetric(float64(faults)/float64(b.N), "worker-minflt/op")
					b.ReportMetric(float64(controller), "controller-KiB")
					b.ReportMetric(float64(concurrent), "combined-RSS-KiB")
				})
			}
		}
	}
}

// Make every completed trial produce an archive so the comparison covers
// decisions, events, boundaries and overrides for the entire campaign.
func TestCostCampaignParity(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		readyPair()
		x := uint64(1)
		for range 5000000 {
			x = x*17 + 3
		}
		Always("prefix", x != 0)
		Boundary()
		// An actor can be delayed through more than one dequeue.
		ch := make(chan int, 3)
		for i := range 3 {
			go func() { ch <- i }()
		}
		<-ch
		<-ch
		<-ch
		for range 3 {
			readyPair()
			reordered()
		}
		Always("capture trial", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Setenv("PONT_OPERATION", "campaign")
	t.Setenv("PONT_TRIALS", "32")
	t.Setenv("PONT_MAX_SQUEEZE", "4")
	baseQuantum := c.quantum
	for _, config := range []struct{ mode, quanta string }{
		{"fifo", ""}, {"mixed", ""}, {"mixed", "65536,4096"},
		{"linucb", ""}, {"auto", ""}, {"auto", "65536,4096"},
	} {
		mode := config.mode
		t.Setenv("PONT_QUANTA", config.quanta)
		t.Setenv("PONT_POLICY", mode)
		var reference []byte
		var referenceSwaps int
		for _, budget := range []string{"0", "65536", "1"} {
			dir := t.TempDir()
			t.Setenv("PONT_CONTROL_DIR", dir)
			t.Setenv("PONT_CHECKPOINT_KIB", budget)
			if _, err := c.Control(42, "parity"); err != nil {
				t.Fatal(err)
			}
			files, err := filepath.Glob(dir + "/bug-*")
			if err != nil || len(files) != 32 {
				t.Fatal(files, err)
			}
			h := sha256.New()
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				h.Write(b)
			}
			if reference == nil {
				reference = h.Sum(nil)
			} else if !bytes.Equal(reference, h.Sum(nil)) {
				t.Fatalf("%s budget %s changed archived trials", mode, budget)
			}
			raw, err := os.ReadFile(dir + "/stats")
			if err != nil {
				t.Fatal(err)
			}
			var s costStats
			if err = json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			if budget == "0" {
				referenceSwaps = s.SchedulerSwaps
			}
			if s.SchedulerSwaps != referenceSwaps || mode == "fifo" && s.MaxSqueezeDuration < 2 {
				t.Fatal("squeeze accounting diverged", s)
			}
			if config.quanta != "" && (len(s.Quanta) != 2 || s.Quanta[0].Trials < 2 || s.Quanta[1].Trials < 2 || c.quantum != baseQuantum || c.cache != nil) {
				t.Fatal("quantum state leaked or missing trials", s)
			}
			if mode == "fifo" && budget == "65536" && s.Resumes == 0 {
				t.Fatal("failed to exercise reuse", s)
			}
			if mode == "fifo" && budget == "1" && s.BudgetEvictions != 1 {
				t.Fatal("failed to exercise eviction", s)
			}
		}
	}
}

func TestFanout(t *testing.T) {
	var r Result
	for range 120 {
		r.Trace = append(r.Trace, 2, 1, 1, 2)
	}
	r.Choices = []Choice{
		{Kind: Select, Candidates: []uint64{4, 7, 8, 9}},
		{Kind: Timer, Candidates: []uint64{1, 2}},
		{Kind: Select, Candidates: []uint64{0, 1, 2}},
	}
	q := campaignTrial{parent: -1}
	children := q.extend(nil, 0, r, 100, 6, 1)
	if len(children) != 6 {
		t.Fatal(children)
	}
	for i, want := range []Override{{Index: 0, Kind: Select, Pick: 1}, {Index: 0, Kind: Select, Pick: 3}, {Index: 2, Kind: Select, Pick: 1}} {
		if got := children[2*i].overrides[0]; got != want {
			t.Fatal(got, want)
		}
		if got := children[2*i+1].plan[0]; got != (Action{40 * i, 1}) {
			t.Fatal(got)
		}
	}
	if n := len(q.extend(nil, 0, r, 2, 6, 1)); n != 2 {
		t.Fatal(n)
	}
	if n := len(q.extend(nil, 0, r, 200, 0, 1)); n != 126 {
		t.Fatal(n)
	}
	// Even with no explicit fanout, a many-way choice must not fill
	// a short queue before the first scheduler mutation gets a turn.
	short := q.extend(nil, 0, r, 4, 0, 1)
	for i := range 2 {
		if !slices.Equal(short[2*i].overrides, []Override{{Index: 0, Kind: Select, Pick: i + 1}}) ||
			!slices.Equal(short[2*i+1].plan, []Action{{Start: i, Duration: 1}}) {
			t.Fatal(short)
		}
	}
	// No subsequent scheduler mutation should invalidate a prior choice.
	for _, q := range children[0].extend(nil, 1, r, 100, 6, 1) {
		if len(q.plan) != 0 || q.overrides[1].Index <= q.overrides[0].Index {
			t.Fatal(q)
		}
	}
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"syscall"
	"testing"
	"testing/synctest"
)

// Eight independent contests, one hidden pair that must both reverse.
// Try every target placement. Each run uses a different simulation seed.
// Wait drains each pair before the next one so all policies face the same
// finite space of eight singles and 28 pairs.
func TestPolicyComparison(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-seed campaign")
	}
	const budget = 13
	var plans [][]Action
	for i := range 8 {
		plans = append(plans, []Action{{i, 1}})
		for j := i + 1; j < 8; j++ {
			plans = append(plans, []Action{{i, 1}, {j, 1}})
		}
	}
	var solved [4]int
	seed := uint64(0)
	for a := range 7 {
		for b := a + 1; b < 8; b++ {
			seed++
			runtime.ResetDsimSeed(seed)
			synctest.Test(t, func(t *testing.T) {
				makeRoot := func(policy int) *Checkpoint {
					c, err := Freeze(func() {
						var reversed [8]bool
						for i := range reversed {
							ch := make(chan int, 2)
							go func() { ch <- 1 }()
							go func() { ch <- 2 }()
							synctest.Wait()
							reversed[i] = <-ch == 2
							<-ch
						}
						Sometimes("precursor", (policy == 0 || policy == 2) && reversed[a] || policy == 3 && reversed[(a+1)%8])
						Always("hidden pair", !(reversed[a] && reversed[b]))
					})
					if err != nil {
						t.Fatal(err)
					}
					return c
				}
				for policy := range solved {
					c := makeRoot(policy)
					defer c.Close()
					var results []Result
					if policy == 2 {
						r, err := c.RunPlan(nil)
						if err != nil {
							t.Fatal(err)
						}
						results = append(results, r)
						for _, i := range rand.New(rand.NewPCG(seed, 42)).Perm(len(plans))[:budget-1] {
							r, err := c.RunPlan(plans[i])
							if err != nil {
								t.Fatal(err)
							}
							results = append(results, r)
						}
					} else {
						report, err := c.SearchTree(budget, 2)
						if err != nil {
							t.Fatal(err)
						}
						results = report.Trials
					}
					if len(results) != budget || decisions(results[0].Trace) != 8 {
						t.Fatalf("unexpected search space seed %d trials %d trace %v", seed, len(results), results[0].Trace)
					}
					for _, r := range results {
						if r.Failed() {
							if r.Status != 0 || len(r.Plan()) != 2 || r.Action.Start != a || r.Then[0].Start != b {
								t.Fatalf("unexpected failure %+v", r)
							}
							solved[policy]++
							break
						}
					}
				}
			})
		}
	}
	t.Logf("%d trials, %d targets: guided %d, no hints %d, uniform %d, misleading %d", budget, seed, solved[0], solved[1], solved[2], solved[3])
}

// Includes Freeze, promotion and cleanup. Rusage covers reaped children
// and their waited descendants. Maxrss is a high-water mark across runs.
func BenchmarkCampaign(b *testing.B) {
	for _, work := range []int{0, 4000000} {
		for _, promote := range []bool{false, true} {
			b.Run(fmt.Sprintf("work=%d/promote=%t", work, promote), func(b *testing.B) {
				runtime.ResetDsimSeed(42)
				var before, after syscall.Rusage
				if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &before); err != nil {
					b.Fatal(err)
				}
				var resumed int
				for b.Loop() {
					c, err := Freeze(func() {
						first := reordered()
						x := uint64(1)
						for range work {
							x = x*17 + 11
						}
						Always("prefix", x != 0)
						Sometimes("early", first)
						Boundary()
						reordered()
						reordered()
					})
					if err != nil {
						b.Fatal(err)
					}
					report, err := c.searchTree(16, 2, promote)
					if e := c.Close(); e != nil {
						b.Fatal(e)
					}
					if err != nil || len(report.Trials) != 16 {
						b.Fatalf("trials %d %v", len(report.Trials), err)
					}
					for _, r := range report.Trials {
						if r.Failed() {
							b.Fatal(r)
						}
					}
					resumed += report.Resumes
				}
				if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &after); err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(after.Minflt-before.Minflt)/float64(b.N), "minor-faults/op")
				b.ReportMetric(float64(after.Maxrss), "peak-child-KiB")
				b.ReportMetric(float64(resumed)/float64(b.N), "resumes/op")
			})
		}
	}
}

func TestLongTraceSites(t *testing.T) {
	for _, size := range []int{64, 65, 127, 128, 129, 1000} {
		n := node{next: 3, limit: size + 3, plan: []Action{{1, 2}}}
		seen := make(map[int]bool)
		for n.available() {
			plan := n.take()
			site := plan[1].Start
			if site < 3 || site >= size+3 || seen[site] {
				t.Fatalf("bad site %d size %d", site, size)
			}
			seen[site] = true
		}
		if len(seen) != size {
			t.Fatal("missed site")
		}
	}
	runtime.ResetDsimSeed(42)
	synctest.Test(t, func(t *testing.T) {
		c, err := Freeze(func() {
			for i := range 128 {
				q := make(chan bool, 2)
				go func() { q <- true }()
				go func() { q <- false }()
				synctest.Wait()
				first := <-q
				<-q
				if i == 64 {
					Always("midpoint", first)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		report, err := c.SearchTree(3, 1)
		if err != nil || len(report.Trials) != 3 {
			t.Fatal(err)
		}
		r := report.Trials[2]
		if r.Action.Start != 64 || !r.Failed() || r.Status != 0 {
			t.Fatalf("missed midpoint %+v", r.Action)
		}
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	})
}

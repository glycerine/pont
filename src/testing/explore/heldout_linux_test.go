// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// Explicit release experiment. Keep the seed range, workloads, budgets and
// policy weights fixed across all arms. Replay each discovered signature.
func TestHeldOutPolicies(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to run release evaluation")
	}
	comparePolicies(t, 1009, 1, 24)
}

// Compare time and search depth at equal budgets, then spend the
// throughput gain on additional trials. Use separate seeds from the
// experiments that motivated the round-size limit.
func TestHeldOutCooperative(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to run release evaluation")
	}
	for _, tc := range []struct{ workers, trials int }{{1, 24}, {24, 24}, {24, 48}} {
		t.Run(fmt.Sprintf("workers%d/trials%d", tc.workers, tc.trials), func(t *testing.T) {
			comparePolicies(t, 5201, tc.workers, tc.trials)
		})
	}
}

func comparePolicies(t *testing.T, first uint64, workers, trials int) {
	t.Setenv("PONT_WORKERS", fmt.Sprint(workers))
	t.Setenv("PONT_OPERATION", "campaign")
	t.Setenv("PONT_FANOUT", "0")
	t.Setenv("PONT_TRIALS", fmt.Sprint(trials))
	t.Setenv("PONT_CAMPAIGN_WALL", "2s")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	type totals struct {
		Solved, Trials, FirstTrial, States int
		FirstNS, WallNS                    int64
	}
	for _, width := range []int{2, 3} {
		for _, hint := range []string{"absent", "informative", "misleading"} {
			for _, mode := range []string{"uniform", "coverage", "hints", "ucb", "mixed", "fifo", "linucb", "auto"} {
				t.Setenv("PONT_POLICY", mode)
				var total totals
				for seed := first; seed < first+16; seed++ {
					sites := rand.New(rand.NewPCG(seed, 9)).Perm(7)
					target := slices.Clone(sites[:width])
					slices.Sort(target)
					// Select one of seven independently schedulable pairs at each stage.
					// The ordered state machine advances only on the selected target sites.
					dir := t.TempDir()
					t.Setenv("PONT_CONTROL_DIR", dir)
					runtime.ResetDsimSeed(seed)
					synctest.Test(t, func(t *testing.T) {
						c, err := Freeze(func() {
							stage := 0
							for i := range 7 {
								ch := make(chan int, 2)
								go func() { ch <- 1 }()
								go func() { ch <- 2 }()
								synctest.Wait()
								rev := <-ch == 2
								<-ch
								if rev {
									Cover(fmt.Sprint("site ", i))
									if stage < len(target) && target[stage] == i {
										stage++
									}
								}
								Sometimes("progress", rev && (hint == "informative" && i == target[0] || hint == "misleading" && i == sites[width]))
							}
							Always("ordered stages", stage != width)
						})
						if err != nil {
							t.Fatal(err)
						}
						defer c.Close()
						if _, err = c.Control(seed, "held-out"); err != nil {
							t.Fatal(err)
						}
						b, err := os.ReadFile(dir + "/stats")
						if err != nil {
							t.Fatal(err)
						}
						var s costStats
						if err = json.Unmarshal(b, &s); err != nil {
							t.Fatal(err)
						}
						// An incomplete arm would bias the paired comparison.
						if s.Seed != seed || s.Policy != mode || s.Fanout != 0 || s.Trials != trials ||
							s.Workers != workers || s.PeakInFlight < min(2, workers) || s.PeakInFlight > workers ||
							s.WallLimitReached || s.Unreachable != 0 || s.DistinctFailures > 1 {
							t.Fatal(s)
						}
						total.Trials += s.Trials
						total.WallNS += s.WallNS
						total.States += s.CoverPoints
						if s.DistinctFailures > 0 {
							files, err := filepath.Glob(dir + "/bug-*")
							if err != nil || len(files) == 0 {
								t.Fatal(files, err)
							}
							b, err = os.ReadFile(files[0])
							if err != nil {
								t.Fatal(err)
							}
							var a Archive
							if err = a.UnmarshalBinary(b); err != nil {
								t.Fatal(err)
							}
							if a.Result.Status != 0 || a.Result.Signature() != `"ordered stages"` {
								t.Fatal(a.Result.Signature())
							}
							if err = c.Replay(a.Result); err != nil {
								t.Fatal(err)
							}
							total.Solved++
							total.FirstTrial += s.FirstFailureTrial
							total.FirstNS += s.FirstFailureNS
						}
					})
				}
				t.Logf("width=%d hint=%s policy=%s solved=%d/16 trials=%d firstTrialSum=%d firstNsSum=%d coverPoints=%d wallNs=%d", width, hint, mode, total.Solved, total.Trials, total.FirstTrial, total.FirstNS, total.States, total.WallNS)
			}
		}
	}
}

// Compare the same hidden read window and later ordering fault across
// policies. Each campaign starts cold. Only the observation can supply
// a hint, and the hint does not identify which later pair must race.
func TestHeldOutQuanta(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to run release evaluation")
	}
	compareQuanta(t, 2001, 16, 16, "", []string{"uniform", "ucb", "mixed", "linucb", "auto"})
}

// Freeze the comparison before changing the automatic strategy rotation.
// Each budget gets the same seeds and all three kinds of guidance.
func TestHeldOutRotation(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to compare rotations")
	}
	for _, budget := range []int{12, 16, 32} {
		compareQuanta(t, 13101, 64, budget, "", []string{"uniform", "mixed"})
		for _, rotation := range []string{"full", "short"} {
			compareQuanta(t, 13101, 64, budget, rotation, []string{"auto"})
		}
	}
}

func compareQuanta(t *testing.T, firstSeed uint64, cases, budget int, rotation string, modes []string) {
	t.Helper()
	t.Setenv("PONT_ROTATION", rotation)
	t.Setenv("PONT_QUANTA", "512,768,1024,1280")
	t.Setenv("PONT_FANOUT", "0")
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	for _, hint := range []string{"absent", "informative", "misleading"} {
		for _, mode := range modes {
			t.Setenv("PONT_POLICY", mode)
			var solved, firstSum, targetTrials int
			for seed := firstSeed; seed < firstSeed+uint64(cases); seed++ {
				rng := rand.New(rand.NewPCG(seed, 17))
				order := rng.Perm(4)
				site := rng.IntN(6)
				runtime.ResetDsimSeed(seed)
				c, err := Freeze(func() {
					var progress uint32
					ch := make(chan uint32, 1)
					go func() { ch <- atomic.LoadUint32(&progress) }()
					for range 3000 {
						atomic.AddUint32(&progress, 1)
					}
					n := int(<-ch)
					near := func(i int) bool {
						center := 512 + 256*i
						return center-48 <= n && n <= center+48
					}
					Sometimes("read window", hint == "informative" && near(order[0]) || hint == "misleading" && near(order[1]))
					for i := range 6 {
						rev := reordered()
						Always("read before reordering", !(rev && i == site && near(order[0])))
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				var first Result
				stats, err := c.campaign(seed, budget, func(_ string, r Result) error {
					if !first.Failed() {
						first = r
					}
					return nil
				})
				if err != nil || stats.Trials != budget || stats.Unreachable != 0 || stats.DistinctFailures > 1 {
					t.Fatal(stats, err)
				}
				targetTrials += stats.Quanta[order[0]].Trials
				if first.Failed() {
					if first.Signature() != `"read before reordering"` || len(first.Plan()) == 0 {
						t.Fatal(first)
					}
					if err := c.Replay(first); err != nil {
						t.Fatal(err)
					}
					solved++
					firstSum += stats.FirstFailureTrial
				}
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("hint=%s policy=%s solved=%d/%d targetTrials=%d/%d firstTrialSum=%d budget=%d rotation=%s", hint, mode, solved, cases, targetTrials, cases*budget, firstSum, budget, rotation)
		}
	}
}

// TestHeldOutGuidance compares the same three fault sites under different
// developer signals. A common hint competes with the useful progress signal.
// Each campaign starts cold. The seed chooses the target, never the reward.
func TestHeldOutGuidance(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to run release evaluation")
	}
	t.Setenv("PONT_QUANTA", "")
	t.Setenv("PONT_POLICY", "auto")
	t.Setenv("PONT_FANOUT", "0")
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	for _, signal := range []string{"none", "sometimes", "state", "maximize", "all"} {
		solved, firstSum := 0, 0
		for seed := uint64(7001); seed <= 7032; seed++ {
			target := rand.New(rand.NewPCG(seed, 19)).Perm(8)[:3]
			slices.Sort(target)
			runtime.ResetDsimSeed(seed)
			c, err := Freeze(func() {
				stage := 0
				if signal == "state" || signal == "all" {
					State("phase", stage)
				}
				for i := range 8 {
					if Buggify(fmt.Sprint("drop ", i)) && stage < len(target) && target[stage] == i {
						stage++
						if signal == "state" || signal == "all" {
							State("phase", stage)
						}
					}
				}
				if signal == "sometimes" || signal == "all" {
					Sometimes("request", true)
					Sometimes("retry", stage > 0)
				}
				if signal == "maximize" || signal == "all" {
					Maximize("progress", stage)
				}
				Always("three drops", stage < len(target))
			})
			if err != nil {
				t.Fatal(err)
			}
			var first Result
			stats, err := c.campaign(seed, 24, func(_ string, r Result) error {
				if !first.Failed() {
					first = r
				}
				return nil
			})
			if err != nil || stats.Trials != 24 || stats.Unreachable != 0 || stats.BuggifyCalls != 8*24 || stats.DistinctFailures > 1 {
				t.Fatal(stats, err)
			}
			if first.Failed() {
				if first.Signature() != `"three drops"` || len(first.Overrides) < 3 {
					t.Fatal(first)
				}
				if err := c.Replay(first); err != nil {
					t.Fatal(err)
				}
				solved++
				firstSum += stats.FirstFailureTrial
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("signal=%s solved=%d/32 firstTrialSum=%d", signal, solved, firstSum)
	}
}

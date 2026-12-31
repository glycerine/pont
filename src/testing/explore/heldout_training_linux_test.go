// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"testing"
)

// Compare rolling history with cold starts on identical trials. The three
// relevant links retain their identity while their encounter order changes.
// In the drift control the relevant links themselves change on every seed.
func TestHeldOutTraining(t *testing.T) {
	if os.Getenv("PONT_HELD_OUT") != "1" {
		t.Skip("set PONT_HELD_OUT=1 to run release evaluation")
	}
	build, err := executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONT_QUANTA", "")
	t.Setenv("PONT_FANOUT", "0")
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	for _, drift := range []bool{false, true} {
		for _, mode := range []string{"uniform", "auto", "linucb"} {
			for _, warm := range []bool{false, true} {
				if warm && mode == "uniform" {
					continue
				}
				t.Setenv("PONT_POLICY", mode)
				t.Setenv("PONT_LEARNING_BUILD", "")
				if warm {
					t.Setenv("PONT_LEARNING_BUILD", build)
				}
				dir := t.TempDir()
				t.Setenv("PONT_CONTROL_DIR", dir)
				solved, firstSum, loaded := 0, 0, 0
				for seed := uint64(8101); seed <= 8132; seed++ {
					rng := rand.New(rand.NewPCG(seed, 41))
					order := rng.Perm(8)
					target := []int{1, 3, 6}
					if drift {
						target = rng.Perm(8)[:3]
					}
					runtime.ResetDsimSeed(seed)
					c, err := Freeze(func() {
						missing := 0
						for _, link := range order {
							if Buggify(fmt.Sprint("drop link ", link)) && (link == target[0] || link == target[1] || link == target[2]) {
								missing++
							}
						}
						State("missing", missing)
						Always("three links lost", missing < 3)
					})
					if err != nil {
						t.Fatal(err)
					}
					var first Result
					stats, err := c.runCampaign(seed, 24, func(_ string, r Result) error {
						if !first.Failed() {
							first = r
						}
						return nil
					}, "transfer")
					if err != nil || stats.Trials != 24 || stats.Unreachable != 0 || stats.WallLimitReached || stats.BuggifyCalls != 192 {
						t.Fatal(stats, err)
					}
					if warm {
						if err := os.Rename(dir+"/training.out", dir+"/training.in"); err != nil {
							t.Fatal(err)
						}
					}
					if stats.TrainingLoaded > 0 {
						loaded++
					}
					if first.Failed() {
						if first.Signature() != `"three links lost"` {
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
				if warm && loaded != 31 || !warm && loaded != 0 {
					t.Fatal("unexpected history use", loaded)
				}
				t.Logf("drift=%v mode=%s warm=%v solved=%d/32 firstTrialSum=%d loaded=%d", drift, mode, warm, solved, firstSum, loaded)
			}
		}
	}
}

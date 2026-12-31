// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"internal/runtime/branch"
	"os"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
)

// Move from a fault into a squeeze and back into a fault. No manual
// markers, and the second discovery must preserve a partly used poll
// budget, the first prefix's observations, and the original actor IDs.
func TestAutomaticMilestones(t *testing.T) {
	for _, width := range []int{1, 3} {
		cooperative(t, width)
		t.Setenv("PONT_POLICY", "hints")
		t.Setenv("PONT_CHECKPOINT_KIB", "65536")
		c, err := FreezeWith(Limits{Quantum: 1024}, func() {
			if !Buggify("open") {
				return
			}
			runtime.GC()
			var n uint32
			for range 1500 {
				atomic.AddUint32(&n, 1)
			}
			Sometimes("first", true)
			if !reordered() {
				return
			}
			Maximize("progress", 2)
			for range 2000 {
				atomic.AddUint32(&n, 1)
			}
			Always("third", !Buggify("finish"))
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var found []Result
		stats, err := c.campaign(42, 24, func(_ string, r Result) error { found = append(found, r); return nil })
		if err != nil || len(found) == 0 || stats.AutomaticPromotions != 2 || stats.CheckpointAdvances != 1 || stats.Resumes < 2 {
			t.Fatalf("width %d: %+v %v", width, stats, err)
		}
		for _, r := range found {
			if len(r.Boundaries) != 0 || len(r.Plan()) == 0 || len(r.Overrides) != 2 || r.ComputeYields == 0 {
				t.Fatal(r)
			}
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// An observation in the last basic block cannot justify parking before
// it. Repeating a named point on every path must not trigger new probes.
func TestAutomaticLateCoverage(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_POLICY", "coverage")
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		Cover("always")
		first := Buggify("first")
		Buggify("second")
		if first {
			Cover("late")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stats, err := c.campaign(42, 8, nil)
	if err != nil || stats.Trials != 4 || stats.CheckpointProbes != 1 || stats.Promotions != 0 || stats.CoverPoints != 2 {
		t.Fatal(stats, err)
	}
}

// Reaching the same scheduler prefix does not suffice if the locating
// replay did not see the same observation at the same safe operation.
func TestAutomaticSiteIdentity(t *testing.T) {
	w := checkpointWatch{site: branch.Site{Actor: 4, Operation: branch.BeforeSelect, Block: 19}}
	for i := range 7 {
		got := w
		switch i {
		case 0:
			got.site.Actor++
		case 1:
			got.site.Operation++
		case 2:
			got.site.Block++
		case 3:
			got.sample.yields++
		case 4:
			got.sample.events++
		case 5:
			got.manual++
		case 6:
			got.target.External = true
		}
		if w.matches(got) {
			t.Fatalf("accepted mismatch %d", i)
		}
	}
}

// A new branch after a fault offers the fault-then-squeeze plan. The
// sibling that changes only the schedule must not generate it again.
func TestAutomaticCoverageOrder(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_POLICY", "coverage")
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		first := Buggify("first")
		if first {
			Cover("new")
		}
		swapped := reordered()
		Always("both", !first || !swapped)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var found []Result
	stats, err := c.campaign(42, 12, func(_ string, r Result) error {
		found = append(found, r)
		return nil
	})
	// One fault and two scheduling contests give eight combinations.
	if err != nil || stats.Trials != 8 || stats.AutomaticPromotions != 1 || stats.Resumes != 3 || len(found) != 2 || slices.Equal(found[0].Plan(), found[1].Plan()) {
		t.Fatalf("trials %d, promotions %d, resumes %d, findings %d: %v", stats.Trials, stats.AutomaticPromotions, stats.Resumes, len(found), err)
	}
	if err := c.Replay(found[0]); err != nil {
		t.Fatal(err)
	}
}

// Forked children would all inherit the same name even after closing
// the handle. Only the plan, not a live snapshot, can safely be reused.
func TestAutomaticExternalFiles(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_POLICY", "auto")
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	dir := t.TempDir()
	c, err := Freeze(func() {
		if !Buggify("first") {
			return
		}
		f, err := os.CreateTemp(dir, "trial-")
		if err != nil {
			panic(err)
		}
		name := f.Name()
		if err := f.Close(); err != nil {
			panic(err)
		}
		Sometimes("ready", true)
		Buggify("next")
		Buggify("last")
		if err := os.Remove(name); err != nil {
			panic(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stats, err := c.campaign(42, 10, func(_ string, r Result) error { t.Fatalf("unexpected failure: %v", r.Status); return nil })
	if err != nil || stats.ExternalSkips != 1 || stats.Promotions != 0 || stats.Resumes != 0 || stats.Trials != 5 {
		t.Fatal(stats, err)
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
}

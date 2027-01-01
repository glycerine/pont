// Copyright 2026 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The baseline cannot finish until its siblings actually execute. A pipe
// is used only for the test rendezvous, after the checkpoint in all paths.
func TestLiveBaseline(t *testing.T) {
	cooperative(t, 4)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	c, err := Freeze(func() {
		Cover("started")
		for i := 0; i < 400; i++ {
			if Buggify("branch") {
				sendByte(pipe[1], 1)
				Always("reached sibling", false)
				return
			}
		}
		for range 3 {
			ok, e := waitReady(pipe[0], monotonic()+int64(3*time.Second))
			if e != 0 || !ok || receiveByte(pipe[0]) != 1 {
				syscall.Exit(98)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.automatic = true
	var findings []Result
	stats, err := c.campaign(42, 4, func(_ string, r Result) error { findings = append(findings, r); return nil })
	if err != nil || len(findings) != 3 || stats.Trials != 4 || stats.EarlyBranches != 3 || stats.PeakInFlight != 4 || stats.Resumes != 3 || stats.AutomaticPromotions != 1 || stats.BaselineTrials != 1 {
		t.Fatalf("findings=%d stats=%+v err=%v", len(findings), stats, err)
	}
	seen := map[int]bool{}
	for _, r := range findings {
		if len(r.Overrides) != 1 || seen[r.Overrides[0].Index] || r.Overrides[0].Index < 64 {
			t.Fatal(r.Overrides)
		}
		seen[r.Overrides[0].Index] = true
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveExpansion(t *testing.T) {
	for _, budget := range []string{"0", "1", "65536"} {
		cooperative(t, 3)
		t.Setenv("PONT_CHECKPOINT_KIB", budget)
		t.Setenv("PONT_POLICY", "fifo")
		c, err := Freeze(func() {
			for range 330 {
				if Buggify("once") {
					Always("found", false)
					return
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		c.automatic = true
		seen := map[int]bool{}
		stats, err := c.campaign(42, 400, func(_ string, r Result) error {
			if len(r.Overrides) != 1 || seen[r.Overrides[0].Index] {
				t.Fatalf("repeated intervention %v", r.Overrides)
			}
			seen[r.Overrides[0].Index] = true
			return nil
		})
		if err != nil || len(seen) != 330 || stats.Trials != 331 || stats.EarlyBranches != 2 {
			t.Fatalf("budget=%s trials=%d unique=%d early=%d err=%v", budget, stats.Trials, len(seen), stats.EarlyBranches, err)
		}
		if (stats.Resumes > 0) != (budget == "65536") {
			t.Fatal(budget, stats.Resumes)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// An ordinary trial finishing before publication is itself the probe.
func TestLiveShortBaseline(t *testing.T) {
	cooperative(t, 2)
	c, err := Freeze(func() { runtime.Gosched(); Buggify("one") })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.automatic = true
	for range 3 {
		stats, err := c.campaign(42, 8, nil)
		if err != nil || stats.EarlyBranches != 0 || stats.Trials != 2 || stats.BaselineTrials != 1 {
			t.Fatal(stats, err)
		}
	}
}

// Only two siblings fit alongside the baseline. Require nine distinct
// siblings to finish before the baseline can return, including reports
// committed while a different branch is still executing.
func TestLiveStream(t *testing.T) {
	for _, memory := range []string{"0", "1", "65536"} {
		cooperative(t, 3)
		t.Setenv("PONT_CONTINUOUS", "true")
		t.Setenv("PONT_CONTROL_DIR", t.TempDir())
		t.Setenv("PONT_CHECKPOINT_KIB", memory)
		t.Setenv("PONT_POLICY", "auto")
		var fds [2]int
		if err := syscall.Pipe2(fds[:], syscall.O_CLOEXEC); err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(fds[0])
		defer syscall.Close(fds[1])
		c, err := Freeze(func() {
			Cover("start")
			for range 400 {
				if Buggify("race") {
					Always("found", false)
					return
				}
			}
			for range 9 {
				ok, e := waitReady(fds[0], monotonic()+int64(3*time.Second))
				if !ok || e != 0 || receiveByte(fds[0]) != 1 {
					syscall.Exit(97)
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		c.automatic = true
		var results []Result
		stats, err := c.campaign(42, 10, func(_ string, r Result) error {
			results = append(results, r)
			sendByte(fds[1], 1)
			return nil
		})
		if err != nil || len(results) != 9 || stats.Trials != 10 || stats.EarlyBranches != 9 || stats.BaselineTrials != 1 || stats.DistinctFailures != 1 || stats.PeakInFlight != 3 {
			t.Fatalf("memory %v found %v err=%v stats=%+v", memory, len(results), err, stats)
		}
		if (stats.Resumes == 9) != (memory == "65536") {
			t.Fatal(memory, stats.Resumes)
		}
		seen := map[int]bool{}
		for _, r := range results {
			if len(r.Overrides) != 1 || seen[r.Overrides[0].Index] {
				t.Fatal(r.Overrides)
			}
			seen[r.Overrides[0].Index] = true
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A long computation may follow only a single contest. Compiler yields
// must offer that alternative even though the decision count stays low.
func TestLiveCompute(t *testing.T) {
	cooperative(t, 2)
	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	c, err := FreezeWith(Limits{Quantum: 64}, func() {
		if Buggify("fast") {
			sendByte(pipe[1], 1)
			return
		}
		var n uint32
		for range 65536 {
			atomic.AddUint32(&n, 1)
		}
		if ready, e := waitReady(pipe[0], monotonic()+int64(3*time.Second)); e != 0 || !ready || receiveByte(pipe[0]) != 1 {
			syscall.Exit(98)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.automatic = true
	stats, err := c.campaign(42, 2, func(_ string, r Result) error { t.Fatalf("baseline ended before sibling: %v", r.Status); return nil })
	if err != nil || stats.EarlyBranches != 1 || stats.Trials != 2 || stats.ComputeYields < 256 {
		t.Fatal(stats, err)
	}
}

// Failed admission of external state must leave the original baseline
// and all planned alternatives available from the initial checkpoint.
func TestLiveExternal(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	dir := t.TempDir()
	c, err := Freeze(func() {
		if err := os.WriteFile(dir+"/side-effect", nil, 0600); err != nil {
			syscall.Exit(99)
		}
		for range 400 {
			Buggify("many")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.automatic = true
	stats, err := c.campaign(42, 3, nil)
	if err != nil || stats.ExternalSkips != 1 || stats.EarlyBranches != 2 || stats.Resumes != 0 || stats.Trials != 3 {
		t.Fatal(stats, err)
	}
}

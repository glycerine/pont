// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// Reuse one supervisor and its mailbox bank across many complete
// campaigns. Promotion opens a private socket in the supervisor, so
// checking the controller's descriptor count alone would miss a leak.
func TestCooperativePromotionSoak(t *testing.T) {
	value := os.Getenv("PONT_CHECKPOINT_SOAK")
	if value == "" {
		t.Skip("set PONT_CHECKPOINT_SOAK to the desired duration")
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		t.Fatalf("invalid duration %q", value)
	}
	fds := func(pid int) int {
		entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	cooperative(t, 4)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	t.Setenv("PONT_POLICY", "auto")
	before := fds(os.Getpid())
	c, err := Freeze(func() { gates(8) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	controllerFD, supervisorFD := fds(os.Getpid()), fds(c.pid)
	var reference Result
	var cycles, resumes int
	var initialDirty, peakDirty int64
	var initialHeap, peakHeap uint64
	start := monotonic()
	for cycles == 0 || monotonic()-start < int64(duration) {
		findings := 0
		stats, err := c.campaign(42, 25, func(_ string, r Result) error {
			findings++
			if cycles == 0 {
				reference = r
			}
			return compareReport(reference, r)
		})
		if err != nil || findings != 1 || stats.GuidedPromotions != 2 || stats.CheckpointAdvances != 1 ||
			stats.Resumes == 0 || stats.LostPromotions != 0 || len(reference.Overrides) != 3 {
			t.Fatalf("cycle %d findings=%d stats=%+v err=%v", cycles, findings, stats, err)
		}
		cycles++
		resumes += stats.Resumes
		if cycles == 1 || cycles%32 == 0 {
			if err := c.Replay(reference); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			dirty, err := privateDirty(c.pid)
			if err != nil {
				t.Fatal(err)
			}
			if cycles == 1 {
				initialDirty, initialHeap = dirty, m.HeapAlloc
			}
			peakDirty, peakHeap = max(peakDirty, dirty), max(peakHeap, m.HeapAlloc)
			if fds(os.Getpid()) != controllerFD || fds(c.pid) != supervisorFD ||
				dirty > initialDirty+8192 || m.HeapAlloc > initialHeap+(8<<20) {
				t.Fatalf("after %d cycles controller fds %d/%d, supervisor fds %d/%d, private dirty KiB %d/%d, heap %d/%d",
					cycles, fds(os.Getpid()), controllerFD, fds(c.pid), supervisorFD, dirty, initialDirty, m.HeapAlloc, initialHeap)
			}
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if fds(os.Getpid()) != before {
		t.Fatal("descriptor leak after close")
	}
	t.Logf("%d campaigns, %d advances, %d resumes, elapsed %s, max live heap %d bytes and initial checkpoint private dirty %d KiB",
		cycles, cycles, resumes, time.Duration(monotonic()-start), peakHeap, peakDirty)
}

// Hold one controller and one root for the entire run. This catches
// cumulative leaks that a succession of short-lived test binaries can hide.
func TestCheckpointSoak(t *testing.T) {
	value := os.Getenv("PONT_CHECKPOINT_SOAK")
	if value == "" {
		t.Skip("set PONT_CHECKPOINT_SOAK to the desired duration")
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		t.Fatalf("invalid duration %q", value)
	}
	fds := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := fds()
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		reordered()
		Boundary()
		readyPair()
		// Replaying the baseline from the promotion injects an
		// in-flight loss. The root retry must complete normally.
		if worker.box.server != 0 && worker.box.choices.N == 0 {
			killWorkerSupervisor()
		}
		Always("second actor first", reordered())
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	root, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	action := Action{decisions(root.Trace[:root.Boundaries[0]]), 1}
	overrides := []Override{{Index: 0, Kind: Select, Pick: 1}}
	reference, err := c.RunChoices([]Action{action}, overrides)
	if err != nil {
		t.Fatal(err)
	}
	baselineFD := fds()
	start := monotonic()
	var count, kills int
	var warmHeap, peakHeap uint64
	var warmDirty, peakDirty int64
	for monotonic()-start < int64(duration) || count == 0 {
		if err = c.promote(root, 0); err != nil {
			t.Fatal(err)
		}
		if err = c.Replay(reference); err != nil {
			t.Fatal(err)
		}
		if count%13 == 0 {
			pid := c.box.server
			if pid <= 1 {
				t.Fatal("missing promoted process")
			}
			if kills%2 == 0 {
				if err = syscall.Kill(pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				err = c.Replay(reference)
			} else {
				err = c.Replay(root)
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.cache != nil || c.box.server != 0 {
				t.Fatal("dead promotion survived retry")
			}
			kills++
		}
		if err = c.release(); err != nil {
			t.Fatal(err)
		}
		if err = c.Replay(root); err != nil {
			t.Fatal(err)
		}
		count++
		if count == 1 || count%128 == 0 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			dirty, err := privateDirty(c.pid)
			if err != nil {
				t.Fatal(err)
			}
			if count == 1 {
				warmHeap, warmDirty = m.HeapAlloc, dirty
			}
			peakHeap = max(peakHeap, m.HeapAlloc)
			peakDirty = max(peakDirty, dirty)
			if fds() != baselineFD || m.HeapAlloc > warmHeap+(8<<20) || dirty > warmDirty+8192 {
				t.Fatalf("after %d cycles fds %d/%d, live heap %d/%d, root private dirty KiB %d/%d", count, fds(), baselineFD, m.HeapAlloc, warmHeap, dirty, warmDirty)
			}
		}
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	if fds() != before {
		t.Fatal("descriptor leak after close")
	}
	t.Logf("%d promotions, %d killed checkpoints, elapsed %s, max live heap %d bytes and root private dirty %d KiB", count, kills, time.Duration(monotonic()-start), peakHeap, peakDirty)
}

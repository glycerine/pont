// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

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

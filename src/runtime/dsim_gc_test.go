// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"testing"
	"time"
)

// Keep a pointer-rich live set while replacing the same slots in a loop.
// Sampling after a fixed number of allocations observes the pacer without
// putting host durations in the trace.
func TestDsimGCPacing(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		delay := os.Getenv("GO_DSIM_DELAY") == "1"
		debug.SetGCPercent(-1)
		type block [128]*int
		keep := make([]*block, 8192)
		for i := range keep {
			keep[i] = new(block)
		}
		runtime.GC()
		debug.SetGCPercent(25)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		prev := m.NumGC
		var points [10]int
		var goals [10]uint64
		j := 0
		for i := 1; i <= 100000 && j < len(points); i++ {
			keep[i%len(keep)] = new(block)
			if i%128 != 0 {
				continue
			}
			if delay {
				for start := runtime.Nanotime(); runtime.Nanotime()-start < int64(30*time.Microsecond); {
				}
			}
			runtime.Gosched()
			runtime.ReadMemStats(&m)
			if m.NumGC != prev {
				points[j], goals[j] = i, m.NextGC
				j++
				prev = m.NumGC
			}
		}
		runtime.KeepAlive(keep)
		if j != len(points) {
			t.Fatalf("only %d automatic cycles", j)
		}
		fmt.Println(points, goals)
		return
	}
	testenv.MustHaveExec(t)
	run := func(delay string) []byte {
		cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=5s"))
		cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_SEED=42", "GOGC=off", "GOMEMLIMIT=off", "GO_DSIM_DELAY="+delay)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	if a, b := run("0"), run("1"); !bytes.Equal(a, b) {
		t.Fatalf("GC completion points or heap goals changed with host delay:\n%s%s", a, b)
	}
}

func TestDsimGCResume(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	checkGCResume(t)
}

func TestDsimGCResumeAfterReset(t *testing.T) {
	if !dsimChild(t, "") {
		return
	}
	runtime.ResetDsimSeed(42)
	checkGCResume(t)
}

func checkGCResume(t *testing.T) {
	t.Helper()
	debug.SetGCPercent(100)
	var m runtime.MemStats
	for i := range 2 {
		runtime.ReadMemStats(&m)
		prev := m.NumGC
		ready := make(chan struct{})
		go func() { close(ready) }()
		if i == 0 {
			runtime.GC()
		} else {
			buf := make([]byte, 16<<20)
			runtime.KeepAlive(buf)
		}
		runtime.ReadMemStats(&m)
		if m.NumGC == prev {
			t.Fatalf("collection %d did not run", i)
		}
		select {
		case <-ready:
			t.Errorf("collection %d yielded to another user goroutine", i)
		default:
			<-ready
		}
	}
}

// Vary only the time reported for identical releases. A slow host must
// not change how much work the scavenger completes between yields.
func TestDsimScavenger(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	batches := func(cost int64) []uintptr {
		const total = 4 << 20
		var s runtime.Scavenger
		var work uintptr
		var points []uintptr
		s.GoMaxProcs = func() int32 { return 1 }
		s.ShouldStop = func() bool { return work >= total }
		s.Scavenge = func(n uintptr) (uintptr, int64) { work += n; return n, cost }
		s.Sleep = func(ns int64) int64 { points = append(points, s.Released()); return ns }
		s.Start()
		s.Wake()
		if !s.BlockUntilParked(int64(time.Second)) {
			t.Fatal("scavenger stalled")
		}
		s.Stop()
		if work != total || len(points) < 2 {
			t.Fatalf("expected bounded batches, got %v", points)
		}
		return points
	}
	fast, slow := batches(int64(50*time.Microsecond)), batches(int64(500*time.Microsecond))
	if !slices.Equal(fast, slow) {
		t.Fatalf("host speed changed release batches: %v vs %v", fast, slow)
	}
}

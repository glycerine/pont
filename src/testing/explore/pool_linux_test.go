// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func cooperative(t *testing.T, n int) {
	t.Helper()
	runtime.ResetDsimSeed(42)
	t.Setenv("PONT_CONTROL_DIR", "unused")
	t.Setenv("PONT_LEARNING_BUILD", "")
	t.Setenv("PONT_OPERATION", "campaign")
	t.Setenv("PONT_WORKERS", strconv.Itoa(n))
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
}

func prepareBatch(t *testing.T, c *Checkpoint, quanta ...uint32) {
	t.Helper()
	for i, q := range quanta {
		c.quantum = q
		if err := c.prepareRun(c.slot(i), nil, nil, 0); err != nil {
			t.Fatal(err)
		}
	}
}

// A child must see just its own page-aligned slot, even when its index
// changes between forks or the promoted supervisor remaps that slot.
func checkWorkerSlot() {
	data, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		syscall.Exit(92)
	}
	mask := uintptr(os.Getpagesize() - 1)
	start := uintptr(unsafe.Pointer(worker.box))
	end := start + ((unsafe.Sizeof(mailbox{}) + mask) &^ mask)
	if strings.Count(string(data), " rw-s ") != 1 || !strings.Contains(string(data), fmt.Sprintf("%x-%x rw-s ", start, end)) {
		syscall.Exit(93)
	}
}

// Trial one blocks until trial three signals. With two workers this
// requires both concurrent execution and refilling behind a straggler.
// The pipe is a test-only barrier, never used by the simulated workload.
func TestCooperativeIsolation(t *testing.T) {
	cooperative(t, 2)
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	heap := 42
	c, err := FreezeWith(Limits{Processes: 3, Timeout: 3 * time.Second}, func() {
		switch worker.box.choices.Quantum {
		case 10001:
			if receiveByte(pipe[0]) != 77 {
				syscall.Exit(90)
			}
		case 10003:
			if !sendByte(pipe[1], 77) {
				syscall.Exit(91)
			}
		}
		checkWorkerSlot()
		Cover(fmt.Sprintf("%d/%d", syscall.Getppid(), heap))
		heap++
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.pid == os.Getpid() {
		t.Fatal("controller owns trial forks")
	}
	for round := range 4 {
		heap = 100 + round
		runtime.GC()
		prepareBatch(t, c, 10001, 10002, 10003, 10004)
		if err := c.runBatch(4); err != nil {
			t.Fatal(err)
		}
		for i := range 4 {
			r, err := c.slot(i).result(nil, nil, 0)
			if err != nil || r.Failed() || r.Quantum != 10001+uint32(i) || len(r.Events) != 1 || r.Events[0].Name != fmt.Sprintf("%d/42", c.pid) {
				t.Fatalf("round %d slot %d: %+v, %v", round, i, r, err)
			}
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := syscall.Wait4(c.pid, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		t.Fatal("root not reaped", err)
	}
}

func TestCooperativeTimeoutAndReuse(t *testing.T) {
	cooperative(t, 2)
	c, err := FreezeWith(Limits{Timeout: 100 * time.Millisecond}, func() {
		switch worker.box.choices.Quantum {
		case 10001:
			for {
			}
		case 10002:
			syscall.Exit(17)
		}
		Cover("ok")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	prepareBatch(t, c, 10001, 10002, 10003, 10004)
	if err := c.runBatch(4); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		r, err := c.slot(i).result(nil, nil, 0)
		if err != nil || r.TimedOut != (i == 0) || i == 0 && r.Status.Signal() != syscall.SIGKILL || i == 1 && r.Status.ExitStatus() != 17 || i >= 2 && (r.Failed() || len(r.Events) != 1) {
			t.Fatal(i, r, err)
		}
	}
	prepareBatch(t, c, 10003, 10004)
	if err := c.runBatch(2); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r, err := c.slot(i).result(nil, nil, 0)
		if err != nil || r.Failed() || r.TimedOut || len(r.Events) != 1 {
			t.Fatal(i, r, err)
		}
	}
}

func TestCooperativeCampaign(t *testing.T) {
	cooperative(t, 4)
	t.Setenv("PONT_QUANTA", "65536,2048,512")
	t.Setenv("PONT_MAX_SQUEEZE", "4")
	t.Setenv("PONT_ROTATION", "short")
	t.Setenv("PONT_POLICY", "auto")
	// Reverse the slow quantum between runs. Reported completion order
	// must not affect the shared policy, coverage or finding order.
	var first []string
	for _, slow := range []uint32{65536, 512} {
		runtime.ResetDsimSeed(42)
		c, err := Freeze(func() {
			if worker.box.choices.Quantum == slow {
				ts := syscall.NsecToTimespec(1000000)
				syscall.Nanosleep(&ts, nil)
			}
			for range 4 {
				Sometimes("swap", reordered())
				if Buggify("drop") {
					Cover("dropped")
				}
			}
			Always("capture every plan", false)
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var results []string
		seen := map[string]bool{}
		stats, err := c.campaign(42, 73, func(name string, r Result) error {
			id := fmt.Sprint(r.Quantum, r.Plan(), r.Overrides)
			if seen[id] {
				t.Fatalf("duplicate branch %s", id)
			}
			seen[id] = true
			b, err := json.Marshal(r)
			results = append(results, name+string(b))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, p := range stats.Policies {
			if p.Trials == 0 || p.Reward != float64(p.Trials) || p.Failures != p.Trials {
				t.Fatal(p)
			}
			total += p.Trials
		}
		if stats.Trials != 73 || stats.Trials != len(results) || stats.BaselineTrials != 3 || total != 70 || stats.PeakInFlight != 4 || stats.Rounds < 3 || stats.CoverPoints != 1 || stats.CombinedTrials == 0 || stats.SchedulerSwaps == 0 {
			t.Fatalf("%+v", stats)
		}
		if first != nil && !slices.Equal(first, results) {
			t.Fatal("trial order or observations changed with completion order")
		}
		first = results
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCooperativeLimits(t *testing.T) {
	cooperative(t, 4)
	if c, err := FreezeWith(Limits{Processes: 4}, func() {}); err == nil {
		c.Close()
		t.Fatal("ignored explicit process cap")
	}
	t.Setenv("PONT_CAMPAIGN_WALL", "1ns")
	c, err := Freeze(func() { reordered() })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.box.limits.Timeout != 0 || c.box.limits.deadline() != 0 {
		t.Fatal("default worker has a deadline")
	}
	s, err := c.campaign(42, 10, nil)
	if err != nil || s.Trials != 1 || !s.WallLimitReached {
		t.Fatal(s, err)
	}
	if err := syscall.Kill(c.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RunPlan(nil); err == nil || c.box != nil {
		t.Fatal("accepted dead supervisor")
	} else if !strings.Contains(err.Error(), fmt.Sprintf("supervisor pid %d terminated by signal 9", c.pid)) {
		t.Fatalf("lost supervisor status: %v", err)
	}
	if _, err := syscall.Wait4(c.pid, nil, syscall.WNOHANG, nil); !errors.Is(err, syscall.ECHILD) {
		t.Fatal(err)
	}
}

// A requested stop completes the current round and still publishes its
// feedback. A finite campaign ignores the optional stop mechanism.
func TestCampaignStop(t *testing.T) {
	cooperative(t, 3)
	dir := t.TempDir()
	t.Setenv("PONT_CONTROL_DIR", dir)
	t.Setenv("PONT_CONTINUOUS", "true")
	c, err := Freeze(func() {
		Buggify("retry")
		Always("invariant", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	calls := 0
	save := func(string, Result) error {
		calls++
		return os.WriteFile(dir+"/stop", nil, 0600)
	}
	stats, err := c.campaign(42, 20, save)
	if err != nil || !stats.Stopped || stats.WallLimitReached || stats.Trials != 1 || calls != 1 || stats.DistinctFailures != 1 {
		t.Fatal(stats, calls, err)
	}
	t.Setenv("PONT_CONTINUOUS", "false")
	stats, err = c.campaign(42, 20, save)
	if err != nil || stats.Stopped || stats.Trials != 2 || calls != 3 {
		t.Fatal(stats, calls, err)
	}
}

// A large machine with a small trial budget must still be able to
// pursue discoveries made after the first interventions.
func TestCooperativeFeedback(t *testing.T) {
	cooperative(t, 24)
	t.Setenv("PONT_POLICY", "auto")
	c, err := Freeze(func() {
		for range 32 {
			Sometimes("injected", Buggify("drop"))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stats, err := c.campaign(42, 24, nil)
	if err != nil || stats.Trials != 24 || stats.Rounds != 6 || stats.PeakInFlight != 5 || stats.CombinedTrials == 0 {
		t.Fatalf("feedback rounds %+v: %v", stats, err)
	}
}

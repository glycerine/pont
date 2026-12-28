// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"context"
	"fmt"
	"hash/maphash"
	"internal/testenv"
	"math/rand"
	randv2 "math/rand/v2"
	"os"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Run each scenario in a fresh process so ResetDsimSeed cannot affect
// other tests. An empty seed exercises entry from normal execution.
func dsimChild(t *testing.T, seed string) bool {
	t.Helper()
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		if runtime.InSimulationMode() != (seed != "") {
			t.Fatalf("unexpected simulation mode for startup seed %q", seed)
		}
		return true
	}
	testenv.MustHaveExec(t)
	cmd := testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=5s")
	cmd.Env = append(os.Environ(), "GO_DSIM_SEED="+seed, "GO_DSIM_TEST_CHILD="+t.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return false
}

func TestDsimMutexClock(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mu.Lock()
		started, done := make(chan struct{}), make(chan struct{})
		release := make(chan struct{})
		go func() {
			close(started)
			mu.Lock()
			<-release
			mu.Unlock()
			close(done)
		}()
		<-started
		// Hold the lock past the starvation threshold in host time only.
		now := time.Now()
		for start := runtime.Nanotime(); runtime.Nanotime()-start < int64(2*time.Millisecond); {
		}
		mu.Unlock()
		mu.Lock()
		// FIFO local scheduling runs the woken waiter before each marker.
		waitForRequeue := func() {
			marker := make(chan struct{})
			go func() { close(marker) }()
			<-marker
		}
		waitForRequeue()
		if !time.Now().Equal(now) {
			t.Fatal("bubble time advanced")
		}
		mu.Unlock()
		if mu.TryLock() {
			waitForRequeue()
			mu.Unlock()
			if mu.TryLock() {
				mu.Unlock()
				t.Error("second loss did not cause a handoff")
			}
		} else {
			t.Error("host time forced a starvation handoff at zero virtual elapsed time")
		}
		close(release)
		<-done
	})
}

func TestDsimResetScheduling(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func() (trace uint16) {
		runtime.ResetDsimSeed(42)
		for i := range 12 {
			if i == 4 {
				runtime.GC()
			}
			done := make(chan struct{})
			go func() { close(done) }()
			// A yield should let the queued goroutine run first.
			runtime.Gosched()
			select {
			case <-done:
				trace |= 1 << i
			default:
				<-done
			}
		}
		return
	}
	const want = 1<<12 - 1
	for range 12 {
		runtime.Gosched()
		if got := replay(); got != want {
			t.Fatalf("unexpected yield order (want vs got): %012b vs %012b", want, got)
		}
	}
}

func TestDsimResetMapIteration(t *testing.T) {
	if !dsimChild(t, "") {
		return
	}
	runtime.ResetDsimSeed(42)
	m := make(map[int]bool, 64)
	for i := range 64 {
		m[i] = true
	}
	order := func() (keys [64]int) {
		i := 0
		for k := range m {
			keys[i] = k
			i++
		}
		return
	}
	var want [8][64]int
	for i := range want {
		want[i] = order()
	}
	if want[0] == want[1] {
		t.Fatal("successive ranges did not explore new orders")
	}
	runtime.ResetDsimSeed(42)
	for i := range want {
		if order() != want[i] {
			t.Fatalf("range %d did not replay", i)
		}
	}
}

// Collector and profiler draws must not change simulated choices.
func TestDsimChoiceReplay(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	ready := make(chan struct{})
	close(ready)
	replay := func(seed uint64, collect bool) (choices uint64, timers [12]int) {
		runtime.ResetDsimSeed(seed)
		if collect {
			runtime.GC()
		}
		for i := range 64 {
			select {
			case <-ready:
				choices |= 1 << i
			case <-ready:
			}
		}
		synctest.Test(t, func(t *testing.T) {
			order := make(chan int, len(timers))
			for i := range timers {
				go func() { time.Sleep(time.Second); order <- i }()
			}
			for i := range timers {
				timers[i] = <-order
			}
		})
		return
	}
	choices, timers := replay(42, false)
	got, order := replay(42, true)
	if got != choices {
		t.Errorf("GC changed select choices: %x vs %x", choices, got)
	}
	if order != timers {
		t.Errorf("GC changed equal-deadline order: %v vs %v", timers, order)
	}
	other, otherOrder := replay(43, false)
	if choices == other || timers == otherOrder {
		t.Error("different seeds should explore different choices")
	}
}

func TestDsimMathRand(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(collect bool) (out [32]uint64) {
		runtime.ResetDsimSeed(42)
		if collect {
			runtime.GC()
		}
		for i := 0; i < len(out); i += 2 {
			out[i] = rand.Uint64()
			out[i+1] = randv2.Uint64()
		}
		return
	}
	if a, b := replay(false), replay(true); a != b {
		t.Errorf("GC shifted math/rand: %x vs %x", a[:2], b[:2])
	}
	read := func() (out [9]byte) {
		runtime.ResetDsimSeed(42)
		if _, err := rand.Read(out[:]); err != nil {
			t.Fatal(err)
		}
		return
	}
	if a, b := read(), read(); a != b {
		t.Errorf("partial word survived reset: %x vs %x", a, b)
	}
}

func TestDsimQueueOverflow(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(collect bool) (order [600]int) {
		runtime.ResetDsimSeed(42)
		if collect {
			runtime.GC()
		}
		results := make(chan int, len(order))
		for i := range order {
			go func() { results <- i }()
		}
		for i := range order {
			order[i] = <-results
		}
		return
	}
	want := replay(false)
	for i, id := range want {
		if id != i {
			t.Fatalf("FIFO dispatch %d ran goroutine %d", i, id)
		}
	}
	for i := range 4 {
		got := replay(i%2 == 0)
		for j := range want {
			if got[j] != want[j] {
				t.Fatalf("dispatch %d: got %d want %d", j, got[j], want[j])
			}
		}
	}
}

// Start small to exercise the compiler's stack-allocated map fast path,
// then grow past one group so the hash seed affects traversal.
func TestDsimMapGrowth(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(collect bool) (out [128]int) {
		runtime.ResetDsimSeed(42)
		if collect {
			runtime.GC()
		}
		m := make(map[int]int)
		for i := range out {
			m[i] = i
		}
		i := 0
		for k := range m {
			out[i] = k
			i++
		}
		return
	}
	if a, b := replay(false), replay(true); a != b {
		t.Errorf("GC changed stack map order: %v vs %v", a[:4], b[:4])
	}
}

func TestDsimMapSeed(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	runtime.ResetDsimSeed(42)
	first := maphash.MakeSeed()
	runtime.ResetDsimSeed(42)
	runtime.GC()
	if first != maphash.MakeSeed() {
		t.Error("GC shifted map seed stream")
	}
}

func TestDsimDefaultProcs(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	runtime.SetDefaultGOMAXPROCS()
	if n := runtime.GOMAXPROCS(0); n != 1 {
		t.Fatalf("SetDefaultGOMAXPROCS changed -onethread to %d Ps", n)
	}
}

func TestDsimCancelOrder(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func() (order [48]int) {
		runtime.ResetDsimSeed(42)
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			seen := make(chan int, len(order))
			for i := range order {
				if i%4 == 0 {
					stop := context.AfterFunc(parent, func() { t.Error("stopped callback ran") })
					if !stop() {
						t.Fatal("callback already started")
					}
				}
				context.AfterFunc(parent, func() { seen <- i })
			}
			cancel()
			for i := range order {
				order[i] = <-seen
			}
		})
		return
	}
	first := replay()
	for i, id := range first {
		if id != i {
			t.Fatalf("callback %d ran at position %d", id, i)
		}
	}
	runtime.GC()
	if other := replay(); first != other {
		t.Fatalf("callback order changed: %v vs %v", first[:8], other[:8])
	}
}

// Compare every event, not just the final state. No ResetDsimSeed here:
// startup and the first use of each random stream are part of replay.
func TestDsimProcessReplay(t *testing.T) {
	checkDsimProcessReplay(t, false)
}

func checkDsimProcessReplay(t *testing.T, unseeded bool) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		if unseeded && runtime.InSimulationMode() {
			t.Fatal("unexpected process simulation")
		}
		var hostDone chan struct{}
		if os.Getenv("GO_DSIM_HOST_DRAWS") == "1" {
			// This timer belongs to the real clock. Let it consume host
			// randomness before the bubble begins its first simulated job.
			hostDone = make(chan struct{})
			time.AfterFunc(0, func() {
				dsimDraws(func() {})
				close(hostDone)
			})
		}
		synctest.Test(t, func(t *testing.T) {
			if hostDone != nil {
				<-hostDone
			}
			if !runtime.InSimulationMode() {
				t.Fatal("bubble replay is disabled")
			}
			var trace bytes.Buffer
			var traceMu sync.Mutex
			start := time.Now()
			record := func(kind string, id int, value uint64) {
				traceMu.Lock()
				defer traceMu.Unlock()
				fmt.Fprintln(&trace, kind, id, synctest.Bgid(), time.Since(start).Nanoseconds(), value)
			}
			const n = 300
			done := make(chan int, n)
			ctx, cancel := context.WithCancel(context.Background())
			for id := range n {
				go func() {
					record("start", id, randv2.Uint64())
					runtime.Gosched()
					time.Sleep(time.Duration(1+id%3) * time.Millisecond)
					record("timer", id, rand.Uint64())
					context.AfterFunc(ctx, func() { record("cancel", id, 0); done <- id })
					done <- id
				}()
			}
			votes := make(map[int]int)
			for i := range n {
				select {
				case id := <-done:
					votes[id] = i
					record("a", id, 0)
				case id := <-done:
					votes[id] = i
					record("b", id, 0)
				}
			}
			if len(votes) != n {
				t.Fatal("missing votes")
			}
			for id, v := range votes {
				record("vote", id, uint64(v))
			}
			cancel()
			for range n {
				delete(votes, <-done)
			}
			if len(votes) != 0 {
				t.Fatal("missing cancellations")
			}
			fmt.Print(trace.String())
		})
		if unseeded && runtime.InSimulationMode() {
			t.Fatal("simulation escaped bubble")
		}
		return
	}
	testenv.MustHaveExec(t)
	run := func(seed, gc string) []byte {
		cmd := testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=5s")
		testenv.CleanCmdEnv(cmd)
		cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_SEED="+seed, "GOGC="+gc)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("seed %s GC %s: %v\n%s", seed, gc, err, out)
		}
		return out
	}
	seed := "42"
	if unseeded {
		seed = ""
	}
	want := run(seed, "100")
	if !unseeded {
		if !bytes.Equal(want, run("00_42#test", "100")) {
			t.Error("padded decimal seed failed to replay")
		}
		if !bytes.Equal(run("3000000000000000000", "100"), run("30000000000000000000", "100")) {
			t.Error("overflowing decimal seed wrapped")
		}
	}
	for _, gc := range []string{"100", "10", "off"} {
		got := run(seed, gc)
		if !bytes.Equal(want, got) {
			a, b := bytes.Split(want, []byte("\n")), bytes.Split(got, []byte("\n"))
			for i := range min(len(a), len(b)) {
				if !bytes.Equal(a[i], b[i]) {
					t.Fatalf("GOGC=%s event %d: %q vs %q", gc, i, a[i], b[i])
				}
			}
			t.Fatalf("GOGC=%s trace lengths %d vs %d", gc, len(a), len(b))
		}
	}
	if !unseeded && bytes.Equal(want, run("43", "100")) {
		t.Fatal("different startup seed replayed same trace")
	}
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"runtime"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// A different inherited heap can move a GC across goroutine creation.
// It must not put a runtime worker between the second and third senders.
func TestGCBetweenContests(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	run := func(gc bool) []uint64 {
		t.Helper()
		c, err := Freeze(func() {
			runtime.Gosched() // Let system work inherited from Freeze park.
			ch := make(chan int, 4)
			for i := range 4 {
				if gc && i == 2 {
					runtime.GC()
				}
				go func() { ch <- i }()
			}
			for range 4 {
				<-ch
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		r, err := c.Run(Action{})
		if err != nil || r.Failed() {
			t.Fatalf("GC=%v: %+v %v", gc, r, err)
		}
		return r.Trace
	}
	if a, b := run(false), run(true); len(a) == 0 || !slices.Equal(a, b) {
		t.Fatalf("no GC %v, GC %v", a, b)
	}
}

func TestBranches(t *testing.T) {
	runtime.ResetDsimSeed(42)
	parent := syscall.Getpid()
	state := 0
	c, err := Freeze(func() {
		Always("private heap", state == 0)
		Always("single worker", syscall.Getpid() != parent && syscall.Getpid() == syscall.Gettid())
		state++
		done := make(chan bool, 2)
		go func() { done <- true }()
		go func() { done <- false }()
		initialized := <-done
		Sometimes("reader first", !initialized)
		Always("initialized", initialized)
		<-done
		runtime.GC()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	}()
	base, err := c.Run(Action{})
	if err != nil || base.Failed() {
		t.Fatalf("FIFO %+v %v", base, err)
	}
	t.Logf("FIFO %+v", base)
	squeeze := Action{Duration: 1}
	r, err := c.Run(squeeze)
	if err != nil || !r.Failed() || len(r.Events) != 2 {
		t.Fatalf("squeeze %+v %v", r, err)
	}
	for i := range 100 {
		if err := c.Replay(base); err != nil {
			t.Fatalf("FIFO %d: %v", i, err)
		}
		if err := c.Replay(r); err != nil {
			t.Fatalf("squeeze %d: %v", i, err)
		}
	}
	if state != 0 {
		t.Fatal("worker changed parent")
	}
	base.Trace[2]++
	if c.Replay(base) == nil {
		t.Fatal("missed altered candidate")
	}
	r.Events = nil
	if c.Replay(r) == nil {
		t.Fatal("missed altered events")
	}
}

// A publisher and eight readers race. The first early read is a hint.
// Three early reads violate the safety property.
func TestSearch(t *testing.T) {
	runtime.ResetDsimSeed(42)
	synctest.Test(t, func(t *testing.T) {
		with := firstFailure(t, true)
		without := firstFailure(t, false)
		t.Logf("first violation with hint at %d, without at %d", with, without)
		if with >= without {
			t.Fatal("hint did not prioritize the publisher")
		}
	})
}

func firstFailure(t *testing.T, hint bool) int {
	c, err := Freeze(func() {
		arrivals := make(chan int, 9)
		for i := range 9 {
			go func() { arrivals <- i }()
		}
		// Keep the observer out of the runnable set until all nine
		// arrivals are queued. Otherwise its wakeup can give the two
		// campaigns different numbers of eligible decisions.
		synctest.Wait()
		ready := false
		early := 0
		for range 9 {
			i := <-arrivals
			if i == 2 {
				ready = true
			} else if i > 2 && !ready {
				early++
			}
		}
		Sometimes("early read", hint && early > 0)
		Always("quorum sees publication", early < 3)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	results, err := c.Search(64)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	seen := map[Action]bool{}
	for i, r := range results {
		if seen[r.Action] {
			t.Fatal("duplicate intervention")
		}
		seen[r.Action] = true
		if r.Failed() && found == 0 {
			t.Logf("first failure on branch %d of %d: %+v", i+1, len(results), r.Action)
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
			if r.Status != 0 || r.Action.Start != 2 || r.Action.Duration != 3 {
				t.Fatal("unexpected counterexample")
			}
			found = i + 1
		}
	}
	if found == 0 {
		t.Fatal("missed failure")
	}
	return found
}

func TestPendingTimer(t *testing.T) {
	runtime.ResetDsimSeed(42)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		done := make(chan time.Time, 1)
		go func() { time.Sleep(time.Second); done <- time.Now() }()
		synctest.Wait()
		c, err := Freeze(func() {
			Always("timer", (<-done).Sub(start) == time.Second)
			Cover("delivered")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		r, err := c.Run(Action{})
		if err != nil || r.Failed() || len(r.Events) != 1 {
			t.Fatalf("timer %+v %v", r, err)
		}
		for range 100 {
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
		if !time.Now().Equal(start) || (<-done).Sub(start) != time.Second {
			t.Fatal("parent clock or channel changed")
		}
	})
}

func TestWorkerExit(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { syscall.Exit(7) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Run(Action{})
	if err != nil || !r.Failed() || r.Status.ExitStatus() != 7 {
		t.Fatalf("exit %+v %v", r, err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkBranch(b *testing.B) {
	for _, name := range []string{"read", "write", "gc"} {
		b.Run(name, func(b *testing.B) {
			runtime.ResetDsimSeed(42)
			heap := make([]byte, 16<<20)
			for i := 0; i < len(heap); i += 4096 {
				heap[i] = 1
			}
			c, err := Freeze(func() {
				if name == "gc" {
					runtime.GC()
				}
				for i := 0; i < len(heap); i += 4096 {
					Always("fresh", heap[i] == 1)
					if name == "write" {
						heap[i]++
					}
				}
			})
			if err != nil {
				b.Fatal(err)
			}
			defer c.Close()
			for b.Loop() {
				if r, err := c.Run(Action{}); err != nil || r.Failed() {
					b.Fatalf("branch %+v %v", r, err)
				}
			}
		})
	}
}

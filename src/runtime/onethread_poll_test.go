// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package runtime_test

import (
	"internal/runtime/branch"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// Each probe has a finite bound so that a missing check fails the test
// even when the timer goroutine cannot run.
func TestOnethreadComputeProgress(t *testing.T) {
	const bound = 4 * branch.DefaultQuantum
	for _, probe := range []struct {
		name string
		run  func(*atomic.Bool) bool
	}{
		{"continue", func(done *atomic.Bool) bool {
			for i := 0; i < bound; i++ {
				if !done.Load() {
					continue
				}
				return true
			}
			return false
		}},
		{"goto", func(done *atomic.Bool) bool {
			n := bound
		again:
			n--
			if !done.Load() && n != 0 {
				goto again
			}
			return done.Load()
		}},
		{"recursion", func(done *atomic.Bool) bool {
			return pollRecurse(done, bound)
		}},
		{"indirect", func(done *atomic.Bool) bool {
			var next func(int) bool
			next = func(n int) bool {
				return done.Load() || n > 0 && next(n-1)
			}
			return next(bound)
		}},
	} {
		t.Run(probe.name, func(t *testing.T) {
			var done atomic.Bool
			go func() { done.Store(true) }()
			if !probe.run(&done) {
				t.Fatal("runnable goroutine starved")
			}
		})
	}
}

//go:noinline
func pollRecurse(done *atomic.Bool, n int) bool {
	return done.Load() || n > 0 && pollRecurse(done, n-1)
}

func TestOnethreadPollPipe(t *testing.T) {
	if runtime.InSimulationMode() {
		t.Skip("real descriptors outside simulation only")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	var done atomic.Bool
	result := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := r.Read(b[:])
		result <- err
		done.Store(true)
	}()
	runtime.Gosched() // let Read park in netpoll
	if _, err := w.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !done.Load() {
		if time.Now().After(deadline) {
			t.Fatal("CPU loop starved ready pipe")
		}
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

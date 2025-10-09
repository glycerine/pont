// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"hash/maphash"
	"math/rand"
	randv2 "math/rand/v2"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

//go:noinline
func registerDsimCallback(finalizer bool, f func()) {
	p := new([128]byte)
	if finalizer {
		runtime.SetFinalizer(p, func(*[128]byte) { f() })
	} else {
		runtime.AddCleanup(p, func(fn func()) { fn() }, f)
	}
}

func TestDsimGCCallbackReplay(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	ready := make(chan struct{})
	close(ready)
	selectBits := func() (bits uint64) {
		for i := range 64 {
			select {
			case <-ready:
				bits |= 1 << i
			case <-ready:
			}
		}
		return
	}
	type trace struct {
		bits   uint64
		timers [12]int
		words  [2]uint64
		bytes  [11]byte
	}
	replay := func(finalizer, noise bool, depth int) (out, callback trace) {
		runtime.ResetDsimSeed(42)
		rand.Read(out.bytes[:1])
		done := make(chan struct{})
		draw := func() {
			if noise {
				callback.bits = selectBits()
				callback.words = [2]uint64{rand.Uint64(), randv2.Uint64()}
				rand.Read(callback.bytes[:3])
			}
			close(done)
		}
		for range depth {
			next := draw
			draw = func() { go next() }
		}
		registerDsimCallback(finalizer, draw)
		runtime.GC()
		<-done
		out.bits = selectBits()
		out.words = [2]uint64{rand.Uint64(), randv2.Uint64()}
		rand.Read(out.bytes[1:])
		synctest.Test(t, func(t *testing.T) {
			order := make(chan int, len(out.timers))
			for i := range out.timers {
				go func() { time.Sleep(time.Second); order <- i }()
			}
			for i := range out.timers {
				out.timers[i] = <-order
			}
		})
		return
	}
	for _, finalizer := range []bool{false, true} {
		for _, depth := range []int{0, 1, 3} {
			want, _ := replay(finalizer, false, depth)
			got, before := replay(finalizer, true, depth)
			_, after := replay(finalizer, true, depth)
			if before != after {
				t.Errorf("callback draws did not reset (finalizer=%v depth=%d)", finalizer, depth)
			}
			if got != want {
				t.Errorf("callback draws changed application replay (finalizer=%v depth=%d)\nwant %+v\n got %+v", finalizer, depth, want, got)
			}
		}
	}
}

// Use enough objects to cross several queue blocks and leave a partial
// block. Keep registration order fixed while reversing the heap layout.
//
//go:noinline
func registerDsimBatch(finalizer, reverse bool, events chan int) {
	var objects [257]*[128]byte
	for i := range objects {
		objects[i] = new([128]byte)
	}
	for id := range objects {
		index := id
		if reverse {
			index = len(objects) - 1 - id
		}
		if finalizer {
			objects[index][0] = byte(id)
			runtime.SetFinalizer(objects[index], func(p *[128]byte) {
				if p[0] != byte(id) {
					events <- -1
					return
				}
				events <- id
			})
		} else {
			runtime.AddCleanup(objects[index], func(n int) { events <- n }, id)
		}
	}
	runtime.KeepAlive(objects)
}

func TestDsimGCCallbackOrder(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	for _, finalizer := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			events := make(chan int, 257)
			registerDsimBatch(finalizer, reverse, events)
			runtime.GC()
			failed := false
			for i := range cap(events) {
				got := <-events
				if got != i && !failed {
					t.Errorf("finalizer=%v reverse=%v: callback %d ran at position %d", finalizer, reverse, got, i)
					failed = true
				}
			}
		}
	}
}

// The first registration must not put the callback worker ahead of peers
// already runnable when the collection discovers the callback.
func TestDsimGCCallbackTiming(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	for _, finalizer := range []bool{false, true} {
		for round := range 3 {
			runtime.ResetDsimSeed(42)
			events := make(chan int, 6)
			registerDsimCallback(finalizer, func() { events <- 5 })
			for i := range 4 {
				go func() { events <- i + 1 }()
			}
			runtime.GC()
			events <- 0
			var trace [6]int
			for i := range trace {
				trace[i] = <-events
			}
			if trace != [6]int{0, 1, 2, 3, 4, 5} {
				t.Errorf("finalizer=%v round=%d events=%v", finalizer, round, trace)
			}
		}
	}
}

func TestDsimGCCallbackMapReplay(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	type trace struct {
		seed  maphash.Seed
		order [64]int
	}
	replay := func(finalizer, noise bool) (out trace) {
		runtime.ResetDsimSeed(42)
		done := make(chan struct{})
		registerDsimCallback(finalizer, func() {
			go func() {
				if noise {
					var tmp sync.Map
					tmp.Store(1, 2)
					_ = maphash.MakeSeed()
				}
				close(done)
			}()
		})
		runtime.GC()
		<-done
		out.seed = maphash.MakeSeed()
		var m sync.Map
		for i := range out.order {
			m.Store(i, true)
		}
		i := 0
		m.Range(func(k, v any) bool { out.order[i] = k.(int); i++; return true })
		return
	}
	for _, finalizer := range []bool{false, true} {
		a, b := replay(finalizer, false), replay(finalizer, true)
		if a.seed != b.seed {
			t.Errorf("callback changed maphash seed (finalizer=%v)", finalizer)
		}
		if a.order != b.order {
			t.Errorf("callback changed sync.Map traversal (finalizer=%v)", finalizer)
		}
	}
}

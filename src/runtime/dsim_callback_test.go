// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"math/rand"
	randv2 "math/rand/v2"
	"runtime"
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
	replay := func(finalizer, noise bool) (out, callback trace) {
		runtime.ResetDsimSeed(42)
		rand.Read(out.bytes[:1])
		done := make(chan struct{})
		registerDsimCallback(finalizer, func() {
			if noise {
				callback.bits = selectBits()
				callback.words = [2]uint64{rand.Uint64(), randv2.Uint64()}
				rand.Read(callback.bytes[:3])
			}
			close(done)
		})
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
		want, _ := replay(finalizer, false)
		got, before := replay(finalizer, true)
		_, after := replay(finalizer, true)
		if before != after {
			t.Errorf("callback draws did not reset (finalizer=%v)", finalizer)
		}
		if got != want {
			t.Errorf("callback draws changed application replay (finalizer=%v)\nwant %+v\n got %+v", finalizer, want, got)
		}
	}
}

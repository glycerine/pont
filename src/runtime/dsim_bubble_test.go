// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"hash/maphash"
	"internal/synctest"
	"math/rand"
	randv2 "math/rand/v2"
	"runtime"
	"testing"
	"time"
)

type dsimBubbleTrace struct {
	bits   uint64
	timers [16]int
	words  [2]uint64
	bytes  [12]byte
	seed   maphash.Seed
}

func dsimDraws(interrupt func()) (out dsimBubbleTrace) {
	ready := make(chan struct{})
	close(ready)
	rand.Read(out.bytes[:1])
	interrupt()
	rand.Read(out.bytes[1:])
	out.words = [2]uint64{rand.Uint64(), randv2.Uint64()}
	out.seed = maphash.MakeSeed()
	for i := range 64 {
		select {
		case <-ready:
			out.bits |= 1 << i
		case <-ready:
		}
	}
	return
}

func dsimBubble(interrupt func()) (out dsimBubbleTrace) {
	synctest.Run(func() {
		out = dsimDraws(interrupt)
		done := make(chan int, len(out.timers))
		for i := range out.timers {
			go func() { time.Sleep(time.Second); done <- i }()
		}
		for i := range out.timers {
			out.timers[i] = <-done
		}
	})
	return
}

// Vary work in a host timer callback while the simulated node pauses
// midway through a random word. Synchronize both sides to avoid relying
// on the host's timer resolution or actual scheduling delays.
func TestDsimBubbleHostTimer(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(noisy bool) (out dsimBubbleTrace) {
		runtime.ResetDsimSeed(42)
		resume := make(chan struct{})
		start := make(chan struct{})
		time.AfterFunc(time.Millisecond, func() {
			<-start
			if noisy {
				dsimDraws(func() {})
			}
			close(resume)
		})
		return dsimBubble(func() { close(start); <-resume })
	}
	a, b := replay(false), replay(true)
	if a.bits != b.bits {
		t.Error("host timer shifted select decisions")
	}
	if a.timers != b.timers {
		t.Error("host timer shifted equal-deadline timers")
	}
	if a.bytes != b.bytes {
		t.Error("host timer consumed partial rand.Read word")
	}
	if a.words != b.words {
		t.Error("host timer shifted math/rand")
	}
	if a.seed != b.seed {
		t.Error("host timer shifted map seed")
	}
}

func TestDsimBubbleSiblings(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(noisy bool) (out dsimBubbleTrace) {
		runtime.ResetDsimSeed(42)
		start, resume := make(chan struct{}), make(chan struct{})
		go func() {
			<-start
			synctest.Run(func() {
				if noisy {
					dsimDraws(func() {})
				}
			})
			close(resume)
		}()
		return dsimBubble(func() { close(start); <-resume })
	}
	if replay(false) != replay(true) {
		t.Error("sibling bubble changed replay")
	}
}

func TestDsimBubbleReset(t *testing.T) {
	if !dsimChild(t, "") {
		return
	}
	noop := func() {}
	// Enter simulation while a bubble is already running. The second reset
	// must also discard bytes cached by the first short read.
	var a, b dsimBubbleTrace
	synctest.Run(func() {
		runtime.ResetDsimSeed(42)
		a = dsimDraws(noop)
		runtime.ResetDsimSeed(42)
		b = dsimDraws(noop)
	})
	if a != b {
		t.Error("active bubble did not reset")
	}
	runtime.ResetDsimSeed(42)
	first, second := dsimBubble(noop), dsimBubble(noop)
	if first.bits == second.bits || first.words == second.words || first.seed == second.seed || first.timers == second.timers {
		t.Fatal("consecutive bubbles repeated a stream")
	}
	runtime.ResetDsimSeed(42)
	if first != dsimBubble(noop) || second != dsimBubble(noop) {
		t.Error("bubble sequence did not reset")
	}
	runtime.ResetDsimSeed(43)
	if first == dsimBubble(noop) {
		t.Error("different seed repeated bubble")
	}
}

func TestDsimBubbleOuterReplay(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	runtime.ResetDsimSeed(42)
	a := dsimDraws(func() {})
	runtime.ResetDsimSeed(42)
	b := dsimDraws(func() { dsimBubble(func() {}) })
	if a != b {
		t.Error("bubble consumed host draws")
	}
}

func TestDsimBubbleCallback(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	noop := func() {}
	for _, finalizer := range []bool{false, true} {
		runtime.ResetDsimSeed(42)
		want := dsimBubble(noop)
		runtime.ResetDsimSeed(42)
		done := make(chan struct{})
		registerDsimCallback(finalizer, func() {
			go func() { dsimBubble(noop); close(done) }()
		})
		runtime.GC()
		<-done
		if got := dsimBubble(noop); got != want {
			t.Errorf("callback bubble shifted application bubble (finalizer=%v)", finalizer)
		}
	}
}

// A reset can occur while multiple simulations are paused at a host
// boundary. Changing which one resumes first must not exchange their seeds.
func TestDsimBubbleResetOrder(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	var start, ack [2]chan struct{}
	ready, done := make(chan struct{}), make(chan struct{})
	var traces [2][2]dsimBubbleTrace
	for i := range 2 {
		start[i], ack[i] = make(chan struct{}), make(chan struct{})
		go func() {
			synctest.Run(func() {
				ready <- struct{}{}
				for round := range 2 {
					<-start[i]
					traces[round][i] = dsimDraws(func() {})
					ack[i] <- struct{}{}
				}
			})
			done <- struct{}{}
		}()
		<-ready
	}
	for round := range 2 {
		runtime.ResetDsimSeed(42)
		for j := range 2 {
			i := j ^ round
			start[i] <- struct{}{}
			<-ack[i]
		}
	}
	<-done
	<-done
	if traces[0] != traces[1] {
		t.Error("resumption order changed live bubble streams")
	}
}

// Finish the bubbles out of creation order. Neither a completed bubble nor
// the gap it occupied may take a stream from a later simulation on reset.
func TestDsimBubbleRetirement(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	const n = 65
	runtime.ResetDsimSeed(42)
	baseline := dsimBubble(func() {})
	var finish [n]chan struct{}
	ready, done := make(chan struct{}), make(chan struct{})
	for i := range n {
		finish[i] = make(chan struct{})
		go func() {
			synctest.Run(func() { ready <- struct{}{}; <-finish[i] })
			done <- struct{}{}
		}()
		<-ready
	}
	for j := range n {
		close(finish[(j*17)%n])
		<-done
		if j%8 == 0 {
			runtime.ResetDsimSeed(42)
			runtime.GC()
		}
	}
	runtime.ResetDsimSeed(42)
	if got := dsimBubble(func() {}); got != baseline {
		t.Fatal("a completed bubble retained a stream after reset")
	}
}

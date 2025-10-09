// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This probe deliberately avoids testing and os, whose initialization can
// start callback workers before the first registration in the workload.
package main

import (
	"runtime"
	"runtime/debug"
)

//go:noinline
func register(finalizer bool, events chan int) {
	obj := new([128]byte)
	if finalizer {
		runtime.SetFinalizer(obj, func(*[128]byte) { events <- 5 })
	} else {
		runtime.AddCleanup(obj, func(id int) { events <- id }, 5)
	}
}

func main() {
	debug.SetGCPercent(-1)
	for _, finalizer := range []bool{false, true} {
		for round := range 4 {
			runtime.ResetDsimSeed(42)
			events := make(chan int, 6)
			register(finalizer, events)
			for i := range 4 {
				go func() { events <- i + 1 }()
			}
			runtime.GC()
			events <- 0
			for want := range 6 {
				if got := <-events; got != want {
					println("finalizer", finalizer, "round", round, "want", want, "got", got)
					panic("callback worker changed dispatch order")
				}
			}
		}
	}
}

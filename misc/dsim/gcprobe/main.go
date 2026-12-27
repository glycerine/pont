// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command gcprobe measures a fixed allocation workload for replay comparisons.
package main

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"time"
)

type block [128]*int

var keep [8192]*block

func main() {
	debug.SetGCPercent(-1)
	// Establish a live set before measuring automatic cycles.
	for i := range keep {
		keep[i] = new(block)
	}
	runtime.GC()
	debug.SetGCPercent(25)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	prev := m.NumGC
	start := time.Now()
	for i := 0; i < 65536; i++ {
		keep[i%len(keep)] = new(block)
		if i%128 == 0 {
			runtime.Gosched()
		}
	}
	elapsed := time.Since(start)
	runtime.ReadMemStats(&m)
	fmt.Printf("cycles=%d next_gc=%d heap_alloc=%d elapsed=%v\n", m.NumGC-prev, m.NextGC, m.HeapAlloc, elapsed)
}

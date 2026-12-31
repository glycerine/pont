// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"math"
	"runtime"
	"runtime/debug"
	"testing"
)

// Check collection positions across fresh roots with different live
// heaps, and on both sides of a promoted boundary.
func TestWorkerGCClock(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	var want Result
	for _, size := range []int{0, 17 << 20} {
		pad := make([]byte, size)
		c, err := Freeze(func() {
			debug.SetMemoryLimit(math.MaxInt64)
			debug.SetGCPercent(-1)
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			start := m.NumGC
			debug.SetGCPercent(25) // 8 MiB of requests per cycle
			for i := 1; i <= 65; i++ {
				if i == 13 {
					Boundary()
				}
				buf := make([]byte, 256<<10)
				runtime.ReadMemStats(&m)
				runtime.KeepAlive(buf)
				Always("collection position", m.NumGC-start == uint32(i/32))
			}
			runtime.KeepAlive(pad)
		})
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.Run(Action{})
		if err != nil || r.Failed() || len(r.Boundaries) != 1 {
			c.Close()
			t.Fatalf("padding %d: %v %+v", size, err, r)
		}
		if size == 0 {
			want = r
		}
		if err = c.Replay(want); err == nil {
			err = c.promote(r, 0)
		}
		if err == nil {
			err = c.Replay(want)
		}
		if closeErr := c.Close(); err != nil || closeErr != nil {
			t.Fatalf("padding %d: replay %v, close %v", size, err, closeErr)
		}
	}
}

// Force direct compiler calls to all three specialized allocation paths.
// Each iteration requests 4 + 16 + 32 bytes on the supported platforms.
//
//go:noinline
func workerSmallAlloc() (*uint32, *[2]uintptr, *[4]*byte) {
	return new(uint32), new([2]uintptr), new([4]*byte)
}

func TestWorkerSmallAllocations(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	c, err := Freeze(func() {
		debug.SetMemoryLimit(math.MaxInt64)
		debug.SetGCPercent(-1)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		start := m.NumGC
		debug.SetGCPercent(1) // 81 units
		for i := 1; i <= 7000; i++ {
			workerSmallAlloc()
			if i == 6000 || i == 7000 {
				runtime.ReadMemStats(&m)
				Always("small allocation charges", m.NumGC-start == uint32(i/7000))
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if r, err := c.Run(Action{}); err != nil || r.Failed() {
		t.Fatal(err, r)
	}
}

// Keep both interface sites cold in the parent. The normal cache update
// draws from the same random stream as heap sampling. An otherwise
// allocation-free loop must not charge those updates to the worker.
//
//go:noinline
func workerInterfaceChecks(x any, wantError bool) bool {
	_, ok := x.(error)
	switch x.(type) {
	case interface{ Timeout() bool }:
		return false
	case error:
		return ok && wantError
	default:
		return !ok && !wantError
	}
}

func TestWorkerInterfaceCaches(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	c, err := Freeze(func() {
		sample := errors.New("test")
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		start := m.Mallocs
		for i := 0; i < 1<<16; i++ {
			if !workerInterfaceChecks(0, false) || !workerInterfaceChecks(sample, true) {
				Always("interface dispatch", false)
				return
			}
		}
		runtime.ReadMemStats(&m)
		Always("no sampled cache allocations", m.Mallocs == start)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if r, err := c.Run(Action{}); err != nil || r.Failed() {
		t.Fatal(err, r)
	}
}

func TestWorkerLargeAllocations(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	c, err := Freeze(func() {
		debug.SetMemoryLimit(math.MaxInt64)
		debug.SetGCPercent(-1)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		start := m.NumGC
		debug.SetGCPercent(25)
		// The 8 MiB request sets a 16 MiB interval at 25 percent.
		for i := 1; i <= 4; i++ {
			buf := make([]byte, 8<<20)
			runtime.ReadMemStats(&m)
			runtime.KeepAlive(buf)
			Always("large allocation interval", m.NumGC-start == uint32(i/2))
		}
		// Even a 64 MiB request cannot raise the interval above 64 MiB
		// at this setting.
		buf := make([]byte, 64<<20)
		runtime.ReadMemStats(&m)
		runtime.KeepAlive(buf)
		Always("bounded interval", m.NumGC-start == 3)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if r, err := c.Run(Action{}); err != nil || r.Failed() {
		t.Fatal(err, r)
	}
}

func TestWorkerGCControls(t *testing.T) {
	runtime.ResetDsimSeed(1106)
	c, err := Freeze(func() {
		debug.SetMemoryLimit(math.MaxInt64)
		debug.SetGCPercent(-1)
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		start := m.NumGC
		buf := make([]byte, 33<<20)
		runtime.ReadMemStats(&m)
		Always("automatic collections disabled", m.NumGC == start)
		runtime.GC()
		runtime.ReadMemStats(&m)
		Always("explicit GC", m.NumGC > start)
		start = m.NumGC
		debug.SetMemoryLimit(16 << 20)
		more := make([]byte, 1<<20)
		runtime.ReadMemStats(&m)
		Always("memory pressure", m.NumGC > start)
		runtime.KeepAlive(buf)
		runtime.KeepAlive(more)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if r, err := c.Run(Action{}); err != nil || r.Failed() {
		t.Fatal(err, r)
	}
}

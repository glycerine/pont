// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestComputeSqueeze(t *testing.T) {
	runtime.ResetDsimSeed(42)
	work := func() {
		var progress uint32
		// Expire one slice and park partway through another. Both the
		// yield count and the exact remaining budget must survive fork.
		for range 1500 {
			atomic.AddUint32(&progress, 1)
		}
		Boundary()
		observed := make(chan uint32, 1)
		go func() { observed <- atomic.LoadUint32(&progress) }()
		for range 2000 {
			atomic.AddUint32(&progress, 1)
		}
		n := <-observed
		Cover(strconv.Itoa(int(n)))
		Always("early snapshot", n < 2600)
	}
	c, err := FreezeWith(Limits{Quantum: 1024}, work)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	base, err := c.RunPlan(nil)
	if err != nil || base.Failed() || base.Quantum != 1024 || base.ComputeYields != 3 || decisions(base.Trace) == 0 {
		t.Fatal(base, err)
	}
	found, err := c.Run(Action{0, 1})
	if err != nil || !found.Failed() || found.Status != 0 {
		t.Fatal(found, err)
	}
	if err := c.promote(base, 0); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Result{base, found, base} {
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	other, err := Freeze(work)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	reduced, err := other.Minimize(found, 10)
	if err != nil || reduced.Quantum != 1024 || !reduced.Failed() {
		t.Fatal(reduced, err)
	}
	if err := other.Replay(reduced); err != nil {
		t.Fatal(err)
	}
	if r, err := other.RunPlan(nil); err != nil || r.ComputeYields != 0 || r.Quantum == 1024 {
		t.Fatal(r, err)
	}
	found.ComputeYields++
	if err := other.Replay(found); err == nil {
		t.Fatal("accepted mismatched compute yield count")
	}
}

// A ready receive doesn't block, even if the compiler folds the poll
// into the receive at the end of the loop. It must still charge the slice.
func TestComputeReadyReceive(t *testing.T) {
	runtime.ResetDsimSeed(42)
	ch := make(chan int, 257)
	for range 256 {
		ch <- 1
	}
	ch <- 0
	c, err := FreezeWith(Limits{Quantum: 64}, func() {
		total := 0
		for x := <-ch; x != 0; x = <-ch {
			total += x
		}
		Always("received all items", total == 256)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.RunPlan(nil)
	if err != nil || r.Failed() || r.ComputeYields != 4 {
		t.Fatal(r, err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package explore

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestSupervisor(t *testing.T) {
	runtime.ResetDsimSeed(42)
	count := func() int {
		f, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(f)
	}
	before := count()
	for range 3 {
		c, err := FreezeWith(Limits{Timeout: 60 * time.Millisecond}, func() {
			if reordered() {
				for {
				}
			}
			Cover("ok")
		})
		if err != nil {
			t.Fatal(err)
		}
		r, err := c.Run(Action{0, 1})
		if err != nil || !r.TimedOut || r.Status.Signal() != syscall.SIGKILL {
			t.Fatalf("timeout %+v %v", r, err)
		}
		r, err = c.Run(Action{})
		if err != nil || r.Failed() || len(r.Events) != 1 {
			t.Fatalf("reuse %+v %v", r, err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := syscall.Wait4(c.pid, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
			t.Fatalf("child not reaped: %v", err)
		}
	}
	if after := count(); after != before {
		t.Fatalf("fds %d -> %d", before, after)
	}
}
func TestRejectResources(t *testing.T) {
	runtime.ResetDsimSeed(42)
	reject := func(l Limits) {
		c, err := FreezeWith(l, func() {})
		if err == nil {
			c.Close()
			t.Fatal("unsafe checkpoint")
		}
	}
	reject(Limits{AddressSpace: 1})
	reject(Limits{Processes: 1})
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	reject(Limits{})
	for _, fd := range fds {
		syscall.Close(fd)
	}
	mem, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_WRITE|syscall.PROT_READ, syscall.MAP_SHARED|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(mem)
	reject(Limits{})
}
func TestLostPromotion(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { reordered(); Boundary(); reordered() })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Run(Action{0, 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.promote(r, 0); err != nil {
		t.Fatal(err)
	}
	pid := c.box.server
	if pid <= 1 {
		t.Fatal("no promotion")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
	if c.cache != nil {
		t.Fatal("stale prefix")
	}
}
func TestDivergence(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { readyPair(); reordered(); Cover("done") })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := range 9 {
		r, err := c.Run(Action{})
		if err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			r.Choices[0].Site++
		case 1:
			r.Choices[0].Actor++
		case 2:
			r.Choices[0].Pick = 1
		case 3:
			r.Choices[0].Candidates[0]++
		case 4:
			r.Trace[1]++
		case 5:
			r.Trace[2]++
		case 6:
			r.Trace = nil
		case 7:
			r.Events[0].Name += "!"
		case 8:
			r.Status = 256
		}
		var d *Divergence
		if !errors.As(c.Replay(r), &d) {
			t.Fatalf("missed corruption %d", i)
		}
		if i < 4 && c.box.used != 0 {
			t.Fatal("worker passed bad choice")
		}
	}
}
func TestArchiveIdentity(t *testing.T) {
	a := Archive{Seed: 2, Setup: "inputs"}
	data, err := a.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err = a.UnmarshalBinary(data); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		v := a
		switch i {
		case 0:
			v.Version++
		case 1:
			v.Settings += "x"
		case 2:
			v.Executable += "x"
		case 3:
			v.Seed++
		case 4:
			v.Setup += "x"
		}
		if v.Validate(a.Seed, a.Setup) == nil {
			t.Fatalf("accepted mutation %d", i)
		}
	}
}

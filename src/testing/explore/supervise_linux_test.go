// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"os"
	"runtime"
	"strings"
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
	reject(Limits{Timeout: -time.Second})
	reject(Limits{Timeout: time.Microsecond})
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

func TestLostPromotionDuringRelease(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { reordered(); Boundary(); reordered() })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.promote(r, 0); err != nil {
		t.Fatal(err)
	}
	pid := c.box.server
	if pid <= 1 {
		t.Fatal("missing promoted process")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
}

func TestOverflowRecovery(t *testing.T) {
	for _, kind := range []string{"trace", "choices", "events"} {
		t.Run(kind, func(t *testing.T) {
			runtime.ResetDsimSeed(42)
			c, err := Freeze(func() {
				if !reordered() {
					Cover("clean")
					return
				}
				switch kind {
				case "trace":
					// Force the next contest across the end without dirtying 512 MiB.
					worker.box.used = len(worker.box.trace()) - 1
					reordered()
				case "choices":
					a, b := make(chan int, 1), make(chan int, 1)
					for range len(worker.box.choices.Words)/8 + 1 {
						select {
						case a <- 1:
							<-a
						case b <- 2:
							<-b
						}
					}
				case "events":
					Cover(string(make([]byte, len(worker.box.data))))
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			want := map[string]string{"trace": "scheduler trace", "choices": "choice", "events": "worker report"}
			if _, err = c.Run(Action{0, 1}); err == nil || !strings.HasPrefix(err.Error(), "explore: "+want[kind]+" buffer exhausted") {
				t.Fatalf("overflow result: %v", err)
			}
			r, err := c.RunPlan(nil)
			if err != nil || r.Failed() || len(r.Events) != 1 || r.Events[0].Name != "clean" {
				t.Fatalf("root reuse failed: %v", err)
			}
		})
	}
}

// Force both messages to be in flight before the controller consumes
// retirement. Losing the supervisor must leave the completed reply intact.
// A stale suffix request sent after death must never execute as a root trial.
func TestRetirementOrdering(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { reordered(); Boundary(); Cover("done") })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	want, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.promote(want, 0); err != nil {
		t.Fatal(err)
	}
	pid := c.box.server
	if pid <= 1 {
		t.Fatal("missing promotion")
	}
	waitMessage := func() {
		t.Helper()
		if ok, e := waitReady(c.fd, monotonic()+int64(2*time.Second)); !ok || e != 0 {
			t.Fatalf("missing control message: %v", e)
		}
	}
	// Delay the acknowledgment read until the suffix worker has exited.
	c.box.promote, c.box.parked = 0, false
	if !sendByte(c.fd, runSuffix) {
		t.Fatal("could not request suffix")
	}
	waitMessage()
	if err = syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if receiveByte(c.fd) != acknowledged {
		t.Fatal("lost worker acknowledgment")
	}
	waitMessage()
	if c.box.status != 0 || c.box.size <= 0 {
		t.Fatal("worker report overwritten during retirement")
	}
	// The queued retirement notification is deliberately left unread.
	if err = c.Replay(want); err != nil {
		t.Fatal(err)
	}
	if c.cache != nil {
		t.Fatal("still serving a dead promotion")
	}
	if err = c.Replay(want); err != nil {
		t.Fatal(err)
	}
}

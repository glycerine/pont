// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && (amd64 || arm64) && !cgo && goexperiment.onethread

package dsim_test

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"testing/explore"
	"testing/synctest"
)

// Freeze after a quarter of the replies, with live pipes and timers.
func TestForkRPC(t *testing.T) {
	seed := uint64(42)
	if value := os.Getenv("GO_DSIM_SEED"); value != "" {
		var err error
		seed, err = strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	runtime.ResetDsimSeed(seed)
	synctest.Test(t, func(t *testing.T) {
		results := startRPC(t)
		const prefix = clients * steps / 4
		const suffix = clients*steps - prefix
		for range prefix {
			<-results
		}
		c, err := explore.Freeze(func() {
			for i := range suffix {
				if i == suffix/2 {
					runtime.GC()
					explore.Boundary()
				}
				explore.Cover(fmt.Sprint(<-results))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if handled, err := c.Control(seed, "rpc-v1"); handled {
			for range suffix {
				<-results
			}
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		base, err := c.Run(explore.Action{})
		if err != nil || base.Failed() || len(base.Events) != suffix {
			t.Fatalf("FIFO status %v events %d err %v", base.Status, len(base.Events), err)
		}
		var changed explore.Result
		for i := range 32 {
			r, err := c.Run(explore.Action{Start: i, Duration: 3})
			if err != nil || r.Failed() || len(r.Events) != suffix {
				t.Fatalf("squeeze status %v events %d err %v", r.Status, len(r.Events), err)
			}
			if !slices.Equal(r.Events, base.Events) {
				changed = r
				break
			}
		}
		if changed.Events == nil {
			t.Fatal("no squeeze changed replies")
		}
		// Start a second squeeze after the forced collection. Its
		// decision index depends on the first intervention's schedule.
		start := 0
		for tr := changed.Trace[:changed.Boundaries[0]]; len(tr) > 0; tr = tr[2+tr[0]:] {
			start++
		}
		var twice explore.Result
		for i := range 32 {
			r, err := c.RunPlan([]explore.Action{changed.Action, {Start: start + i, Duration: 3}})
			if err != nil || r.Failed() || len(r.Events) != suffix {
				t.Fatalf("second squeeze status %v events %d err %v", r.Status, len(r.Events), err)
			}
			if !slices.Equal(r.Events[:suffix/2], changed.Events[:suffix/2]) {
				t.Fatal("second squeeze changed earlier replies")
			}
			if !slices.Equal(r.Events, changed.Events) {
				twice = r
				break
			}
		}
		if twice.Events == nil {
			t.Fatal("second squeeze never changed a later reply")
		}
		t.Logf("%d suffix replies, %d FIFO trace words, plan %+v", suffix, len(base.Trace), twice.Plan())
		for i := range 100 {
			for _, r := range []explore.Result{base, changed, twice} {
				if err := c.Replay(r); err != nil {
					t.Fatalf("replay %d %+v: %v", i, r.Plan(), err)
				}
			}
		}
		for range suffix {
			<-results
		}
	})
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && amd64 && !cgo && goexperiment.onethread

package dsim_test

import (
	"fmt"
	"runtime"
	"slices"
	"testing"
	"testing/explore"
	"testing/synctest"
)

// Freeze after a quarter of the replies, with live pipes and timers.
func TestForkRPC(t *testing.T) {
	runtime.ResetDsimSeed(42)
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
				}
				explore.Cover(fmt.Sprint(<-results))
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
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
		t.Logf("%d suffix replies, %d FIFO trace words, first changed action %+v", suffix, len(base.Trace), changed.Action)
		for i := range 100 {
			for _, r := range []explore.Result{base, changed} {
				if err := c.Replay(r); err != nil {
					t.Fatalf("replay %d %+v: %v", i, r.Action, err)
				}
			}
		}
		for range suffix {
			<-results
		}
	})
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package runtime_test

import (
	"testing"
	"testing/synctest"
)

func TestStickyReceiveTiming(t *testing.T) {
	for _, mode := range []string{"direct", "single", "multi", "regular"} {
		for _, timing := range []string{"ready", "parked"} {
			t.Run(mode+"/"+timing, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c := make(chan int, 2)
					other := make(chan int)
					done := make(chan int, 1)
					if timing == "ready" {
						c <$ 42
					}
					go func() {
						var v int
						switch mode {
						case "direct":
							v = <$c
						case "single":
							select {
							case v = <$c:
							}
						case "multi":
							select {
							case v = <$c:
							case <-other:
							}
						case "regular":
							v = <-c
						}
						done <- v
					}()
					synctest.Wait()
					if timing == "parked" {
						c <$ 42
					}
					v := <-done
					want := 0
					if mode == "regular" {
						want = 1
					}
					if v != 42 || len(c) != want {
						t.Errorf("got %d len=%d, want 42 len=%d", v, len(c), want)
					}
				})
			})
		}
	}
}

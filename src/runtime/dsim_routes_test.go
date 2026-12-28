// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"internal/goexperiment"
	"internal/testenv"
	"os"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type dsimPeer interface{ peer() }
type dsimServer int
type dsimClient string

func (dsimServer) peer() {}
func (dsimClient) peer() {}

type dsimRouteKey struct {
	Region int
	Path   [2]any
	Peer   dsimPeer
}

// Replay the fan-out of a simulated cluster in fresh processes. Late seeding
// preserves the process hash secrets, so native traversal can change the
// order of both the sends and the goroutines they start.
func TestDsimRouteReplay(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		if os.Getenv("GO_DSIM_ROUTE_MODE") == "late" {
			runtime.ResetDsimSeed(42)
		}
		synctest.Test(t, func(t *testing.T) {
			peers := make(map[dsimPeer]int)
			routes := make(map[dsimRouteKey]int)
			// All deadlines share a location pointer and identical values.
			deadlines := make(map[time.Time]struct{})
			var shared, timers sync.Map
			peers[nil] = -1
			for i := range 48 {
				var peer dsimPeer = dsimServer(i)
				if i%2 != 0 {
					peer = dsimClient(fmt.Sprint(i))
				}
				key := dsimRouteKey{Region: i % 3, Path: [2]any{peer, nil}}
				if i%4 != 0 {
					key.Peer = peer
				}
				peers[peer] = i
				routes[key] = i
				shared.Store(key, i)
				deadline := time.Now().Add(time.Duration(i) * time.Millisecond)
				deadlines[deadline] = struct{}{}
				timers.Store(deadline, struct{}{})
			}
			done := make(chan int, len(peers))
			for p, v := range peers {
				if peers[p] != v {
					t.Fatal("peer lookup")
				}
				go func() { done <- v }()
			}
			fmt.Print("peers")
			for range len(peers) {
				fmt.Print(" ", <-done)
			}
			fmt.Print("\nroutes")
			for k, v := range routes {
				if routes[k] != v {
					t.Fatal("route lookup")
				}
				fmt.Print(" ", v)
			}
			fmt.Print("\nshared")
			shared.Range(func(k, v any) bool { fmt.Print(" ", v); return true })
			fmt.Print("\ndeadlines")
			for k := range deadlines {
				fmt.Print(" ", time.Until(k).Milliseconds())
			}
			fmt.Print("\ntimers")
			timers.Range(func(k, v any) bool { fmt.Print(" ", time.Until(k.(time.Time)).Milliseconds()); return true })
			fmt.Println()
		})
		return
	}
	testenv.MustHaveExec(t)
	run := func(mode string) [][]byte {
		cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=5s"))
		seed := ""
		if mode == "startup" {
			seed = "42"
		}
		cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_SEED="+seed, "GO_DSIM_ROUTE_MODE="+mode)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return bytes.Split(out, []byte("\n"))
	}
	for _, mode := range []string{"late", "startup", "bubble"} {
		if mode == "bubble" && !goexperiment.BubbleReplay {
			continue
		}
		a, b := run(mode), run(mode)
		for i, name := range []string{"peers", "routes", "shared", "deadlines", "timers"} {
			want := 49
			if i == 0 {
				want++
			}
			if len(a) <= i || len(b) <= i || len(bytes.Fields(a[i])) != want || !bytes.Equal(a[i], b[i]) {
				t.Errorf("%s: %s traversal incomplete or changed across runs", mode, name)
			}
		}
	}
}

// A subscriber set has no unique values to use as ordering tokens. Check
// that broadcast order follows channel creation, even through an interface.
func TestDsimSubscriberReplay(t *testing.T) {
	// This assertion targets the default stable ordering policy.
	if !dsimChild(t, "42", "GO_DSIM_MAP_ORDER=") {
		return
	}
	synctest.Test(t, func(t *testing.T) {
		type endpoint struct{ Out chan int }
		subscribers := make(map[chan int]struct{})
		var boxed sync.Map
		var channels [64]chan int
		for i := range channels {
			channels[i] = make(chan int, 2)
		}
		for i := range channels {
			ch := channels[(17*i)%len(channels)]
			subscribers[ch] = struct{}{}
			boxed.Store(endpoint{ch}, struct{}{})
		}
		subscribers[nil] = struct{}{}
		boxed.Store(endpoint{}, struct{}{})
		seq := 0
		for ch := range subscribers {
			if ch == nil {
				if seq != 0 {
					t.Fatal("nil channel did not sort first")
				}
				continue
			}
			ch <- seq
			seq++
		}
		if seq != len(channels) {
			t.Fatalf("broadcast to %d subscribers", seq)
		}
		seq = 0
		boxed.Range(func(k, v any) bool {
			out := k.(endpoint).Out
			if out == nil {
				if seq != 0 {
					t.Fatal("boxed nil channel did not sort first")
				}
				return true
			}
			out <- seq
			seq++
			return true
		})
		if seq != len(channels) {
			t.Fatalf("boxed broadcast to %d subscribers", seq)
		}
		for i, ch := range channels {
			if a, b := <-ch, <-ch; a != i || b != i {
				t.Fatalf("subscriber %d received broadcast positions %d and %d", i, a, b)
			}
		}
	})
}

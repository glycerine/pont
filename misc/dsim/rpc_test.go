// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package dsim_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

// TestSimulatedRPC compares the order, virtual completion time and
// bubble-local goroutine ID of every reply across fresh processes.
func TestSimulatedRPC(t *testing.T) {
	if os.Getenv("GO_DSIM_RPC_CHILD") == "1" {
		simulateRPC(t)
		return
	}
	run := func(seed int, noise, gc string) []byte {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSimulatedRPC$", "-test.timeout=4s")
		cmd.Env = append(os.Environ(), "GODEBUG=", "GO_DSIM_RPC_CHILD=1", "GO_DSIM_SEED="+strconv.Itoa(seed), "GO_DSIM_HOST_DRAWS="+noise, "GOGC="+gc)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, out)
		}
		if bytes.Count(out, []byte("\n")) != clients*steps+1 || !bytes.HasSuffix(out, []byte("PASS\n")) {
			t.Fatalf("seed %d: incomplete trace", seed)
		}
		return out
	}
	traces := make(map[string]bool)
	for seed := range 64 {
		want := run(seed, "0", "100")
		traces[string(want)] = true
		for _, gc := range []string{"off", "10", "100"} {
			got := run(seed, "1", gc)
			if !bytes.Equal(want, got) {
				lines := bytes.Split(got, []byte("\n"))
				for i, line := range bytes.Split(want, []byte("\n")) {
					if !bytes.Equal(line, lines[i]) {
						t.Fatalf("seed %d GOGC=%s reply %d: want %q, got %q", seed, gc, i, line, lines[i])
					}
				}
			}
		}
	}
	if len(traces) != 64 {
		t.Fatalf("only %d distinct traces", len(traces))
	}
}

const clients = 12
const steps = 16

func simulateRPC(t *testing.T) {
	// The timer and its synchronization channels belong to the host.
	// The simulated nodes only exchange data over in-memory pipes.
	startHost, host := make(chan struct{}), make(chan struct{})
	time.AfterFunc(time.Millisecond, func() {
		<-startHost
		if os.Getenv("GO_DSIM_HOST_DRAWS") == "1" {
			ready := make(chan struct{})
			close(ready)
			for range 173 {
				select {
				case <-ready:
				case <-ready:
				}
				rand.Uint64()
			}
			runtime.GC()
		}
		close(host)
	})
	synctest.Test(t, func(t *testing.T) {
		results := startRPC(t)
		for i := range clients * steps {
			if i == clients*steps/4 {
				close(startHost)
				<-host
			}
			fmt.Println(<-results)
		}
	})
}

func startRPC(t *testing.T) <-chan [4]int {
	start := time.Now()
	results := make(chan [4]int, clients*steps)
	for id := range clients {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			var buf [1]byte
			for range steps {
				if _, err := b.Read(buf[:]); err != nil {
					t.Error(err)
					return
				}
				time.Sleep(time.Duration(1+rand.IntN(3)) * time.Millisecond)
				buf[0]++
				if _, err := b.Write(buf[:]); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() {
			defer a.Close()
			for step := range steps {
				if err := a.SetDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
					t.Error(err)
					return
				}
				buf := [1]byte{byte(step)}
				if _, err := a.Write(buf[:]); err != nil {
					t.Error(err)
					return
				}
				if _, err := a.Read(buf[:]); err != nil || buf[0] != byte(step+1) {
					t.Errorf("reply %v %v", buf, err)
					return
				}
				results <- [4]int{id, step, int(time.Since(start).Milliseconds()), int(synctest.Bgid())}
			}
		}()
	}
	return results
}

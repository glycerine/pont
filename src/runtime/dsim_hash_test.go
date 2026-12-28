// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"internal/goexperiment"
	"internal/testenv"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// A lazily initialized cache and map growth both consume internal random
// draws. Whether a node hits a warm cache must not change its routing seed.
func TestDsimRoutingSeed(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	var cache sync.Map
	replay := func(noise bool) (out [8]maphash.Seed) {
		runtime.ResetDsimSeed(42)
		synctest.Test(t, func(t *testing.T) {
			cache.Load("node")
			if noise {
				m := make(map[float64]int)
				for i := range 2000 {
					m[math.NaN()] = i
				}
				runtime.KeepAlive(m)
			}
			for i := range out {
				out[i] = maphash.MakeSeed()
			}
		})
		return
	}
	cold, warm, noisy := replay(false), replay(false), replay(true)
	if cold != warm {
		t.Error("cache initialization shifted routing seeds")
	}
	if noisy != warm {
		t.Error("NaN hashing shifted routing seeds")
	}
}

// Compare the exact routing decisions across independent hash tables and
// process hash keys. Neither host nor simulated seeds may change meaning
// when passed across a bubble boundary.
func TestDsimRoutingHash(t *testing.T)       { checkDsimRouting(t, false) }
func TestDsimComparableRouting(t *testing.T) { checkDsimRouting(t, true) }

func checkDsimRouting(t *testing.T, comparableKeys bool) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		host := maphash.MakeSeed()
		before := maphash.String(host, "host")
		if os.Getenv("GO_DSIM_LATE") == "1" {
			runtime.ResetDsimSeed(42)
		}
		var seed maphash.Seed
		var end uint64
		synctest.Test(t, func(t *testing.T) {
			seed = maphash.MakeSeed()
			if maphash.String(host, "host") != before {
				t.Fatal("host seed changed in bubble")
			}
			for _, size := range []int{1, 4, 7, 8, 15, 16, 17, 49, 128, 129, 512, 771} {
				s := strings.Repeat("endpoint/", 90)[:size]
				end = maphash.String(seed, s)
				var h maphash.Hash
				h.SetSeed(seed)
				h.Write([]byte(s[:size/2]))
				h.WriteString(s[size/2:])
				if end != h.Sum64() || end != maphash.Bytes(seed, []byte(s)) {
					t.Fatal("inconsistent byte routing")
				}
				if comparableKeys {
					key := struct {
						Zone   string
						Path   [2]any
						Weight complex128
					}{s, [2]any{dsimClient(s), int16(size)}, complex(1.25, -2)}
					var mixed maphash.Hash
					mixed.SetSeed(seed)
					mixed.WriteString("route")
					maphash.WriteComparable(&mixed, key)
					fmt.Printf("%x %x ", maphash.Comparable(seed, key), mixed.Sum64())
				} else {
					fmt.Printf("%x ", end)
				}
			}
		})
		if maphash.String(seed, strings.Repeat("endpoint/", 90)[:771]) != end {
			t.Fatal("seed changed after bubble exit")
		}
		return
	}
	testenv.MustHaveExec(t)
	for _, late := range []string{"0", "1"} {
		if late == "0" && !goexperiment.BubbleReplay {
			continue
		}
		run := func() []byte {
			cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$"))
			cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_SEED=", "GO_DSIM_LATE="+late)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			return out
		}
		if a, b := run(), run(); !bytes.Equal(a, b) {
			t.Errorf("late=%s: same routes changed hashes (%s vs %s)", late, bytes.Fields(a)[0], bytes.Fields(b)[0])
		}
	}
}

// In a PIE executable the globals and time.Local move across processes.
var dsimGlobalNodes [16]int

func TestDsimRelocatedRouting(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		synctest.Test(t, func(t *testing.T) {
			seed := maphash.MakeSeed()
			type key struct {
				Node *int
				Path [2]*int
			}
			for i := range dsimGlobalNodes {
				k := &dsimGlobalNodes[i]
				fmt.Printf("%x %x %x\n", maphash.Comparable(seed, k), maphash.Comparable(seed, key{k, [2]*int{k, nil}}), maphash.Comparable(seed, time.Now()))
				time.Sleep(time.Second)
			}
		})
		return
	}
	testenv.MustHaveExec(t)
	run := func() []byte {
		cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$"))
		cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_SEED=42")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	if a, b := run(), run(); !bytes.Equal(a, b) {
		t.Errorf("global pointer, composite, and deadline hashes changed: %s vs %s", bytes.Split(a, []byte("\n"))[0], bytes.Split(b, []byte("\n"))[0])
	}
}

// Reuse the same simulation seed while shifting the heap and host channel
// numbering. Neither should affect routing by a simulated endpoint.
func TestDsimChannelRouting(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(noise int) (trace [64]uint64) {
		runtime.ResetDsimSeed(42)
		synctest.Test(t, func(t *testing.T) {
			seed := maphash.MakeSeed()
			var endpoints [64]chan int
			pad := make([]*[128]byte, noise)
			for i := range pad {
				pad[i] = new([128]byte)
			}
			for i := range endpoints {
				endpoints[i] = make(chan int)
			}
			for i, c := range endpoints {
				trace[i] = maphash.Comparable(seed, c)
			}
			runtime.KeepAlive(pad)
		})
		return
	}
	if a, b := replay(0), replay(200); a != b {
		t.Errorf("repeated subscriber hashes differed: %x vs %x", a[:2], b[:2])
	}
}

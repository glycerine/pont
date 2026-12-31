// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"encoding/json"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

func TestIndependentRoots(t *testing.T) {
	path := os.Getenv("PONT_ARCHIVE_TEST")
	if path == "" {
		path = filepath.Join(t.TempDir(), "replay.pont")
		for _, mode := range []string{"record", "replay"} {
			cmd := testenv.Command(t, os.Args[0], "-test.run=^TestIndependentRoots$", "-test.v")
			cmd.Env = append(os.Environ(), "PONT_ARCHIVE_TEST="+path, "PONT_MODE="+mode, "GO_DSIM_SEED=42")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s %v %s", mode, err, out)
			}
			t.Logf("%s", out)
		}
		return
	}
	a := Archive{Seed: 42, Setup: "pair-v1"}
	replay := os.Getenv("PONT_MODE") == "replay"
	if replay {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if a.UnmarshalBinary(data[:len(data)-1]) == nil {
			t.Fatal("accepted truncated archive")
		}
		if err := a.UnmarshalBinary(data); err != nil {
			t.Fatal(err)
		}
		if a.Setup != "pair-v1" || a.Seed != 42 {
			t.Fatal("wrong fixture")
		}
		// Perturb process-wide goroutine numbers outside the bubble.
		for range 37 {
			done := make(chan bool)
			go func() { close(done) }()
			<-done
		}
	}
	runtime.ResetDsimSeed(a.Seed)
	synctest.Test(t, func(t *testing.T) {
		c, err := Freeze(func() {
			readyPair()
			for range 64 {
				reordered()
			}
			ch := make(chan bool, 2)
			time.AfterFunc(time.Second, func() { ch <- true })
			time.AfterFunc(time.Second, func() { ch <- false })
			Sometimes("first", <-ch)
			<-ch
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if replay {
			if err := c.Replay(a.Result); err != nil {
				t.Fatal(err)
			}
			return
		}
		a.Result, err = c.RunChoices([]Action{{0, 1}}, []Override{{Kind: Select, Pick: 1}, {Index: 1, Kind: Timer, Pick: 1}})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		data, err := a.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("JSON %d bytes, archive %d bytes", len(raw), len(data))
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	})
}

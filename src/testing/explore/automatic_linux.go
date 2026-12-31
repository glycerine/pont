// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"os"
	"strconv"
)

var probing bool
var errExplicit = errors.New("explore: test supplies its own checkpoint")

// ControlTest is the entry point for the Ogilvie test harness. The callback
// runs the complete testing lifecycle for one top-level test, including
// subtests, parallel barriers and cleanups. It returns false on test failure.
// Explicit workloads retain their own setup, assertions and checkpoints.
func ControlTest(name string, run func() (ok, skipped bool)) (handled bool, err error) {
	seed, err := strconv.ParseUint(os.Getenv("GO_DSIM_SEED"), 10, 64)
	if err != nil {
		return false, err
	}
	setup := "go-test-v1/" + name
	// For replay, the runner already knows which kind of test wrote
	// the archive. Do not probe under a different replay stream.
	if os.Getenv("PONT_EXPLICIT") == "1" {
		return false, nil
	}
	// An ordinary test constructs its entire fixture after the fork.
	// Allow room for setup and GC growth, still subject to RLIMIT_AS.
	c, err := freeze(Limits{}, 16<<30, func() {
		probing = true
		// A test may start a helper copy of its executable.
		os.Unsetenv("PONT_TEST")
		ok, skipped := run()
		if skipped {
			events = append(events, Event{Kind: "skip", Name: name})
		}
		Always(name, ok)
	})
	if err != nil {
		return false, err
	}
	c.automatic = true
	handled, err = c.Control(seed, setup)
	if errors.Is(err, errExplicit) {
		handled, err = false, nil
	}
	return handled, errors.Join(err, c.Close())
}

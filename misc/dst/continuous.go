// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/dst/bugs"
	"golang.org/x/sys/unix"
)

// Ogilvie reports one CPU to the single-threaded runtime. The runner can
// use every CPU in its Linux affinity mask by launching separate processes.
func availableWorkers(jobs int) int {
	set := unix.NewCPUSet(65536)
	if err := unix.SchedGetaffinityDynamic(0, set); err != nil {
		return 1
	}
	return max(1, min(explore.MaxWorkers, min(256, set.Count())/jobs))
}

func (o campaignOptions) context() context.Context {
	if o.continuous != nil {
		return o.continuous
	}
	return context.Background()
}

func (o campaignOptions) stopping() bool {
	return o.continuous != nil && o.continuous.Err() != nil
}

// A pass bounds the time spent on one test and the size of the learner's
// queue. Only model updates, findings and an optional journal survive a
// pass. Never accumulate unbounded slices of IDs or reports in the runner.
func (o campaignOptions) runContinuously(s *bugs.Store, binary string, seed uint64, budget int, timeout time.Duration, names []string, pattern string) error {
	if o.report == "" {
		o.report = defaultReport
	}
	if o.journal != nil {
		seed += o.journal.pass
	}
	fmt.Fprintf(os.Stderr, "Continuous search starting at seed %d. Tests selected %d, worker limit per test %d. Press Ctrl-C to stop.\n", seed, len(names), o.workers)
	progress := campaignProgress{announced: make(map[string]bool)}
	for !o.stopping() {
		if err := o.runPass(s, "campaign", binary, "", seed, budget, timeout, names, pattern, &progress); err != nil {
			return err
		}
		if o.stopping() {
			break
		}
		if o.journal != nil {
			if err := o.journal.advance(); err != nil {
				return err
			}
		}
		seed++
	}
	fmt.Fprintf(os.Stderr, "Stopped after %d reported trials. Findings saved %d, test timeouts %d.\n", progress.trials, progress.findings, progress.timeouts)
	return nil
}

type campaignProgress struct {
	trials, findings, timeouts uint64
	last                       time.Time
	announced                  map[string]bool
}

// Announce the first finding in each test as soon as it has been saved.
// A suite pass may take hours. Restored journal entries don't count as
// new work in this invocation.
func (p *campaignProgress) completed(r *testResult, seed uint64) {
	p.trials += uint64(r.trials)
	p.findings += uint64(len(r.IDs))
	if r.TimedOut {
		p.timeouts++
	}
	if len(r.IDs) > 0 && !p.announced[r.Test] {
		p.announced[r.Test] = true
		fmt.Fprintf(os.Stderr, "Finding in %s at seed %d. Saved ID %s\n", r.Test, seed, r.IDs[0])
	}
	if time.Since(p.last) >= 10*time.Second {
		fmt.Fprintf(os.Stderr, "Seed %d, %s. Trials so far %d, findings saved %d.\n", seed, r.Test, p.trials, p.findings)
		p.last = time.Now()
	}
}

func (o campaignOptions) publishPass(results []testResult, ids []string) error {
	reportable := false
	for _, r := range results {
		if !r.Stopped || len(r.IDs) > 0 {
			reportable = true
			break
		}
	}
	// A forced stop during setup has no new data. Preserve the last report.
	if !reportable {
		return nil
	}
	data, err := campaignJSON(results)
	if err != nil {
		return err
	}
	if err = writeOutput(o.report, append(data, '\n')); err != nil {
		return fmt.Errorf("write campaign report %q: %w", o.report, err)
	}
	if o.ids {
		if err := json.NewEncoder(os.Stdout).Encode(ids); err != nil {
			return err
		}
	}
	return nil
}

// Continuous tests can emit the same coverage and failure messages on
// every trial for days. Keep bounded diagnostics for harness errors.
type diagnosticTail []byte

func (tail *diagnosticTail) Write(b []byte) (int, error) {
	const limit = 8192
	n := len(b)
	if n >= limit {
		*tail = append((*tail)[:0], b[n-limit:]...)
	} else {
		if drop := len(*tail) + n - limit; drop > 0 {
			*tail = (*tail)[:copy(*tail, (*tail)[drop:])]
		}
		*tail = append(*tail, b...)
	}
	return n, nil
}

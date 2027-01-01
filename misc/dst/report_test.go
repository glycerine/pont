// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCampaignSummary(t *testing.T) {
	results := []testResult{
		{Test: "TestOne", IDs: []string{"a", "b"}, Stats: json.RawMessage(`{"Trials":3,"SchedulerSwaps":5,"SqueezedTrials":2,"DistinctFailures":1,"CombinedTrials":2,"ComputeYields":1184369,"BuggifyCalls":6,"BuggifyTrials":2,"BuggifyFires":3}`)},
		{Test: "TestSkip", Stats: json.RawMessage(`{"Trials":2,"Skipped":2,"SchedulerSwaps":0}`)},
		{Test: "TestSlow", IDs: []string{"c"}, TimedOut: true, Error: "context deadline exceeded\nsignal: killed"},
		{Test: "TestError", Error: "exit status 2"},
	}
	out, err := campaignSummary(results)
	if err != nil {
		t.Fatal(err)
	}
	compact := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"Tests selected 4", "Tests completed 2", "Tests skipped 1",
		"Completed trials 5", "Compute yields 1,184,369", "Trials with scheduler swaps 2", "Scheduler swaps 5", "Trials with combined interventions 2",
		"Buggify calls 6", "Trials with injected faults 2", "Faults injected 3",
		"Distinct failures 1", "Findings saved 3", "Runner timeouts 1", "Other runner errors 1",
		"Incomplete tests (2)", "TestSlow: context deadline exceeded signal: killed", "TestError: exit status 2",
	} {
		if !strings.Contains(compact, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestCheckpointSummary(t *testing.T) {
	out, err := campaignSummary([]testResult{
		{Stats: json.RawMessage(`{"Trials":6,"CheckpointProbes":2,"AutomaticPromotions":1,"ExternalSkips":1,"CheckpointBudgetKiB":65536,"PeakRetained":3,"DiscoveriesDeferred":2,"MultiCheckpointRounds":1}`)},
		{Stats: json.RawMessage(`{"Trials":8,"CheckpointProbes":3,"ExternalSkips":2,"CheckpointBudgetKiB":1024,"PeakRetained":2,"DiscoveriesDeferred":1,"MultiCheckpointRounds":2}`)},
	})
	compact := strings.Join(strings.Fields(out), " ")
	if err != nil || !strings.Contains(compact, "Checkpoint probes 5") ||
		!strings.Contains(compact, "Automatic promotions 1") ||
		!strings.Contains(compact, "Peak checkpoints per test 3") ||
		!strings.Contains(compact, "Rounds using multiple checkpoints 3") ||
		!strings.Contains(compact, "Discoveries checked later 3") ||
		!strings.Contains(compact, "Checkpoints skipped for host I/O 3") {
		t.Fatal(out, err)
	}
}

func TestPolicySummary(t *testing.T) {
	summary, err := campaignSummary([]testResult{
		{Stats: json.RawMessage(`{"Trials":4,"Policies":[{"Name":"linucb","Trials":2},{"Name":"fifo","Trials":1}]}`)},
		{Stats: json.RawMessage(`{"Trials":2,"Policies":[{"Name":"fifo","Trials":1},{"Name":"mixed","Trials":0}]}`)},
	})
	if err != nil || !strings.Contains(summary, "fifo 2, linucb 2") || strings.Contains(summary, "mixed") {
		t.Fatal(summary, err)
	}
}

func TestCampaignOutput(t *testing.T) {
	d := t.TempDir()
	dst := filepath.Join(d, "dst")
	if out, err := exec.Command("go", "build", "-o", dst, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// Exercise the CLI with a fast workload, a failed process and a deadline.
	workload := filepath.Join(d, "workload")
	const script = `#!/bin/sh
if [ "$PONT_LIST_TESTS" = 1 ]; then
    printf 'PONT_TESTS_V1\nTestOK\n'
    if [ "$2" = '-test.run=' ]; then
        printf 'TestError\nTestSlow\n'
    fi
    echo PONT_TESTS_END
    if [ "$2" != '-test.run=legacy' ]; then echo PONT_AUTO_POLICY_V1; fi
    exit 0
fi
case "$PONT_TEST" in
    TestError) exit 2 ;;
    TestSlow) exec sleep 30 ;;
esac
printf '{"Seed":%s,"Policy":"%s","Trials":1}\n' "$GO_DSIM_SEED" "$PONT_POLICY" > stats
: > done
`
	if err := os.WriteFile(workload, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(flags ...string) (string, string, error) {
		// This legacy fixture has no pool protocol. Exercise a finite pass.
		args := append([]string{"-bin", workload, "-seed", "18446744073709551615", "-resume", t.TempDir(), "-timeout", "1s", "-trials", "64", "-workers", "1"}, flags...)
		cmd := exec.Command(dst, append(args, "campaign")...)
		cmd.Dir = d
		cmd.Env = append(os.Environ(), "TMPDIR="+d)
		var out, log bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &log
		err := cmd.Run()
		return out.String(), log.String(), err
	}
	out, log, err := run("-run", "legacy")
	if err == nil || !strings.Contains(log, "rebuild") || out != "" {
		t.Fatalf("accepted legacy workload for auto: %q %q %v", out, log, err)
	}
	out, log, err = run("-run", "TestOK", "-workers", "4")
	if err == nil || !strings.Contains(log, "lacks -workers") || out != "" {
		t.Fatalf("silent serial fallback: %q %q %v", out, log, err)
	}
	out, log, err = run("-run", "legacy", "-policy", "mixed")
	if err != nil || !strings.Contains(out, "Tests completed") {
		t.Fatalf("legacy override: %q %q %v", out, log, err)
	}
	out, log, err = run()
	if err == nil || !strings.Contains(out, "Incomplete tests (2)") ||
		!strings.Contains(out, "TestSlow: context deadline exceeded") ||
		!strings.Contains(out, "TestError: exit status 2") ||
		!strings.Contains(out, defaultReport) || strings.Contains(out+log, `"Trials"`) {
		t.Fatalf("stdout %q, stderr %q, error %v", out, log, err)
	}
	raw, err := os.ReadFile(filepath.Join(d, defaultReport))
	var suite []testResult
	if err != nil || json.Unmarshal(raw, &suite) != nil || len(suite) != 3 ||
		suite[0].Error != "" || suite[1].TimedOut || !suite[2].TimedOut {
		t.Fatalf("report %s, error %v", raw, err)
	}
	out, log, err = run("-run", "TestOK", "-report", "custom.json", "-ids")
	if err != nil || out != "[]\n" || !strings.Contains(log, "Tests completed") || strings.Contains(log, "Incomplete tests") {
		t.Fatalf("stdout %q, stderr %q, error %v", out, log, err)
	}
	raw, err = os.ReadFile(filepath.Join(d, "custom.json"))
	var single struct {
		Test string
		IDs  []string
		Seed uint64
	}
	if err != nil || json.Unmarshal(raw, &single) != nil || single.Test != "TestOK" ||
		single.IDs == nil || single.Seed != ^uint64(0) {
		t.Fatalf("report %s, error %v", raw, err)
	}
}

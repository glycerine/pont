// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/glycerine/pont/dst/bugs"
	"testing/explore"
)

func TestCampaignCorpus(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "ordering.test")
	if out, err := exec.Command("go", "test", "-c", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Chdir(d) // Keep the default campaign report with the temporary corpus.
	s, err := bugs.Open(filepath.Join(d, "bugs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(op, input string) {
		t.Helper()
		if err := (campaignOptions{}).runWorkload(s, op, binary, "TestOrdering", input, 42, 128, 30000000000); err != nil {
			t.Fatal(err)
		}
	}
	run("campaign", "")
	ids, err := s.IDs()
	if err != nil || len(ids) == 0 {
		t.Fatalf("ids %v %v", ids, err)
	}
	var original string
	for _, id := range ids {
		r, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		var a explore.Archive
		if err = a.Inspect(r.Archive); err != nil {
			t.Fatal(err)
		}
		if len(a.Result.Plan()) > 1 && len(a.Result.Overrides) == 2 {
			original = id
			break
		}
	}
	if original == "" {
		t.Fatal("missing combined intervention")
	}
	before, err := s.Binary(original)
	if err != nil {
		t.Fatal(err)
	}
	run("reduce", original)
	ids, err = s.IDs()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		r, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Parent != original {
			continue
		}
		var a explore.Archive
		if err = a.Inspect(r.Archive); err != nil {
			t.Fatal(err)
		}
		if len(a.Result.Plan()) != 1 || len(a.Result.Overrides) != 2 {
			t.Fatalf("unexpected reduction %+v", a.Result)
		}
		run("replay", id)
		after, err := s.Binary(original)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("original changed", err)
		}
		return
	}
	t.Fatal("missing reduced record")
}

// The same scheduling plans must reach the same bug even if neither
// checkpoint fits. Only the physical cost of executing those plans changes.
func TestCooperativePromotion(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "demo.test")
	if out, err := exec.Command("go", "test", "-c", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var id string
	var first int
	for _, kib := range []int64{65536, 1} {
		opts := campaignOptions{workers: 4, checkpointKiB: kib, fresh: true, report: filepath.Join(d, "report.json")}
		if err := opts.runWorkload(s, "campaign", binary, "^TestThreeRareEvents$", "", 42, 3001, time.Minute); err != nil {
			t.Fatal(err)
		}
		var r struct {
			Trials, PeakInFlight, FirstFailureTrial, MaxDepth                                   int
			GuidedPromotions, CheckpointAdvances, MaxPromotedBoundary, Resumes, BudgetEvictions int
			IDs                                                                                 []string
		}
		b, err := os.ReadFile(opts.report)
		if err != nil || json.Unmarshal(b, &r) != nil || len(r.IDs) != 1 || r.Trials != 1+3*999 || r.PeakInFlight != 4 || r.MaxDepth != 3 || r.FirstFailureTrial == 0 {
			t.Fatalf("budget %d KiB: %v %s", kib, err, b)
		}
		if kib == 1 {
			if r.BudgetEvictions != 2 || r.Resumes != 0 || r.IDs[0] != id || r.FirstFailureTrial != first {
				t.Fatalf("eviction changed the campaign: %+v", r)
			}
		} else {
			if r.GuidedPromotions != 2 || r.CheckpointAdvances != 1 || r.MaxPromotedBoundary != 2 || r.Resumes < 2 {
				t.Fatalf("missing stage: %+v", r)
			}
			id, first = r.IDs[0], r.FirstFailureTrial
		}
	}
	record, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	var a explore.Archive
	if err := a.Inspect(record.Archive); err != nil || !a.Result.Failed() || len(a.Result.Overrides) != 3 || len(a.Result.Boundaries) != 2 {
		t.Fatalf("incomplete finding: overrides=%v boundaries=%v err=%v", a.Result.Overrides, a.Result.Boundaries, err)
	}
	for _, op := range []string{"replay", "reduce"} {
		if err := (campaignOptions{}).runWorkload(s, op, binary, "", id, 42, 16, 30*time.Second); err != nil {
			t.Fatal(op, err)
		}
	}
}

func TestCampaignFlags(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "ordering.test")
	if out, err := exec.Command("go", "test", "-c", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(opts campaignOptions) error {
		return opts.runWorkload(s, "campaign", binary, "TestOrdering", "", 42, 24, 30*time.Second)
	}
	for _, opts := range []campaignOptions{{workers: -1}, {workers: 65}, {jobs: 5, workers: 64}, {jobs: 257}, {inputs: "key"}, {maxSqueeze: 33}, {rotation: "short"}, {rotation: "invalid", quanta: "auto"}, {policy: "mixed", rotation: "full", quanta: "auto"}, {quanta: "auto", quantum: 512}, {quanta: "1,1"}, {quantum: -1}, {quantum: 1 << 32}, {policy: "typo"}, {fanout: -1}, {fanout: 100001}, {checkpointKiB: -1}, {wall: -1}, {wall: time.Minute}} {
		if run(opts) == nil {
			t.Fatalf("accepted invalid opts %+v", opts)
		}
	}
	t.Setenv("PONT_WORKERS", "invalid")
	t.Setenv("PONT_FANOUT", "invalid")
	t.Setenv("PONT_QUANTUM", "invalid")
	t.Setenv("PONT_QUANTA", "invalid")
	single := filepath.Join(d, "one-child.json")
	if err := run(campaignOptions{policy: "mixed", fanout: 1, report: single}); err != nil {
		t.Fatal(err)
	}
	var narrow struct{ Fanout, Trials, MaxDepth, CombinedTrials int }
	raw, err := os.ReadFile(single)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &narrow); err != nil {
		t.Fatal(err)
	}
	if narrow.Fanout != 1 || narrow.Trials != narrow.MaxDepth+1 || narrow.CombinedTrials < 1 {
		t.Fatalf("unexpected single-child search %+v", narrow)
	}
	t.Setenv("PONT_CHECKPOINT_KIB", "-1")
	t.Setenv("PONT_POLICY", "typo")
	t.Setenv("PONT_CAMPAIGN_WALL", "bad")
	for _, mode := range []string{"fifo", "coverage", "hints", "uniform", "mixed", "ucb", "linucb", "auto"} {
		report := filepath.Join(d, "report.json")
		for _, wall := range []time.Duration{time.Nanosecond, 0} {
			opts := campaignOptions{policy: mode, checkpointKiB: 65536, wall: wall, report: report}
			if err := run(opts); err != nil {
				t.Fatal(err)
			}
			var stats struct {
				Policy           string
				Seed             uint64
				Trials           int
				WallLimitReached bool
				BaselineTrials   int
				Policies         []struct {
					Name   string
					Trials int
				}
			}
			b, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(b, &stats); err != nil {
				t.Fatal(err)
			}
			want := 24
			if wall > 0 {
				want = 1
			}
			if stats.Seed != 42 || stats.Policy != mode || stats.Trials != want || stats.WallLimitReached != (wall > 0) {
				t.Fatal(stats)
			}
			if stats.BaselineTrials != 1 || mode != "auto" && len(stats.Policies) != 0 {
				t.Fatal(stats)
			}
			if mode == "auto" {
				total := stats.BaselineTrials
				seen := map[string]bool{}
				for _, p := range stats.Policies {
					if seen[p.Name] || wall == 0 && p.Trials == 0 {
						t.Fatal(stats)
					}
					total += p.Trials
					seen[p.Name] = true
				}
				if total != want || len(seen) != 7 {
					t.Fatal(stats)
				}
			}
		}
	}
}

func TestComputeCampaign(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "batch.test")
	if out, err := exec.Command("go", "test", "-c", "-covermode=atomic", "-coverpkg=./demo", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "bugs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(opts campaignOptions, op, id string) error {
		return opts.runWorkload(s, op, binary, "TestBrokenBatch", id, 42, 12, 30*time.Second)
	}
	opts := campaignOptions{quantum: 1024, policy: "mixed", report: filepath.Join(d, "stats.json")}
	if err := (campaignOptions{quanta: "auto"}).runWorkload(s, "campaign", binary, "TestBrokenBatch", "", 42, 5, time.Second); err == nil {
		t.Fatal("accepted a budget smaller than the number of roots")
	}
	// Exercise the same FIFO and squeezed schedules before and after
	// the fix. Check progress so an absent reader cannot hide the bug.
	for _, tc := range []struct {
		test     string
		failures int
	}{{"TestBatch", 0}, {"TestBrokenBatch", 1}} {
		if err := opts.runWorkload(s, "campaign", binary, tc.test, "", 42, 12, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(opts.report)
		// The reader can go first at either yield or after the final
		// publication. Only the middle read sees a partially built batch.
		var stats struct{ Quantum, Trials, ComputeYields, DistinctFailures, FirstFailureTrial int }
		if err != nil || json.Unmarshal(data, &stats) != nil || stats.Quantum != 1024 || stats.Trials != 3 || stats.ComputeYields != 6 || stats.DistinctFailures != tc.failures || stats.FirstFailureTrial != 2*tc.failures {
			t.Fatalf("%s stats %s: %v", tc.test, data, err)
		}
	}
	ids, err := s.IDs()
	if err != nil || len(ids) == 0 {
		t.Fatal(ids, err)
	}
	for _, op := range []string{"replay", "reduce"} {
		if err := run(campaignOptions{quantum: 512}, op, ids[0]); err == nil {
			t.Fatal("accepted quantum override on", op)
		}
		if err := run(campaignOptions{}, op, ids[0]); err != nil {
			t.Fatal(err)
		}
	}

	// Find the same bug without supplying its quantum. Each successful
	// record must stand on its own after the adaptive search has ended.
	for _, opts := range []campaignOptions{
		{quanta: "auto", report: filepath.Join(d, "auto.json")},
		{quanta: "65536,512,1024", policy: "ucb", report: filepath.Join(d, "custom.json")},
	} {
		for _, test := range []string{"TestBatch", "TestBrokenBatch"} {
			if err := opts.runWorkload(s, "campaign", binary, test, "", 42, 12, 30*time.Second); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(opts.report)
			var stats struct {
				Quantum, Trials, ComputeYields, DistinctFailures int
				IDs                                              []string
				Policy                                           string
				Quanta                                           []struct{ Quantum, Trials, ComputeYields, Failures int }
			}
			if err != nil || json.Unmarshal(data, &stats) != nil || stats.Quantum != 0 {
				t.Fatal(string(data), err)
			}
			if opts.policy == "" && stats.Policy != "auto" || opts.policy != "" && stats.Policy != opts.policy {
				t.Fatal(stats)
			}
			var trials, yields, failures int
			for _, q := range stats.Quanta {
				want := 0
				if test == "TestBrokenBatch" {
					// The custom grid exhausts all six reader placements
					// at 512 polls, three of them inside publication.
					want = map[int]int{512: 3, 1024: 1}[q.Quantum]
				}
				if q.Trials == 0 || q.Failures != want {
					t.Fatal(stats)
				}
				trials += q.Trials
				yields += q.ComputeYields
				failures += q.Failures
			}
			if trials != stats.Trials || yields != stats.ComputeYields || failures != len(stats.IDs) || stats.DistinctFailures != min(1, failures) || (failures > 0) != (test == "TestBrokenBatch") {
				t.Fatal(test, stats)
			}
		}
	}
	ids, err = s.IDs()
	if err != nil || len(ids) == 0 {
		t.Fatal(ids, err)
	}
	for _, id := range ids {
		rec, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		var a explore.Archive
		if err := a.Inspect(rec.Archive); err != nil || (a.Result.Quantum != 1024 && a.Result.Quantum != 512) || !a.Result.Failed() {
			t.Fatal(a.Result, err)
		}
		if err := run(campaignOptions{}, "replay", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"record", "replay", "reduce"} {
		if err := run(campaignOptions{quanta: "auto"}, op, ids[0]); err == nil {
			t.Fatal("accepted quantum search on", op)
		}
	}
}

// No Boundary, hints, or even an import of testing/explore. The first
// workload exposes progressively deeper choices. The second always has
// the same three choices, so the two promotions require compiler coverage.
func TestAutomaticCheckpoints(t *testing.T) {
	d := t.TempDir()
	s, err := bugs.Open(filepath.Join(d, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, mode := range []string{"off", "default", "atomic"} {
		covered := mode != "off"
		binary := filepath.Join(d, mode+".test")
		flags := []string{"test", "-c", "-tags=pontfixture"}
		switch mode {
		case "off":
			flags = append(flags, "-cover=false")
		case "atomic":
			flags = append(flags, "-covermode=atomic", "-coverpkg=./test_vectors/unmarked")
		}
		if out, err := exec.Command("go", append(flags, "-o", binary, "./test_vectors/unmarked")...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		for _, tc := range []struct {
			test            string
			workers, trials int
			kib             int64
			policy          string
			promotions      int
		}{
			{"TestRareChoices", 4, 3001, 65536, "auto", 2},
			{"TestGates", 1, 512, 65536, "auto", 2},
			{"TestGates", 4, 512, 65536, "coverage", 2},
			{"TestGates", 4, 64, 0, "coverage", 0},
			{"TestGates", 4, 64, 65536, "fifo", 0},
		} {
			if !covered && tc.test == "TestGates" {
				tc.promotions = 0
				tc.trials = 64
			}
			if covered && tc.test == "TestRareChoices" {
				continue
			}
			opts := campaignOptions{workers: tc.workers, checkpointKiB: tc.kib, policy: tc.policy, fresh: true, report: filepath.Join(d, "report.json")}
			if err := opts.runWorkload(s, "campaign", binary, "^"+tc.test+"$", "", 42, tc.trials, time.Minute); err != nil {
				t.Fatal(err)
			}
			var r struct {
				Trials, CheckpointProbes, AutomaticPromotions, CoveragePromotions, CheckpointAdvances, Resumes, CoverPoints int
				IDs                                                                                                         []string
			}
			b, err := os.ReadFile(opts.report)
			if err != nil || json.Unmarshal(b, &r) != nil || r.AutomaticPromotions != tc.promotions ||
				r.CheckpointProbes != tc.promotions || (!covered && (r.CoveragePromotions != 0 || r.CoverPoints != 0)) ||
				(covered && (r.CoveragePromotions != tc.promotions || r.CoverPoints == 0)) {
				t.Fatalf("%s %+v: %v %s", binary, tc, err, b)
			}
			if tc.promotions == 0 {
				continue
			}
			if r.Resumes == 0 || r.CheckpointAdvances != 1 || len(r.IDs) != 1 || tc.test == "TestRareChoices" && r.Trials != 2998 {
				t.Fatalf("missing continuation: %+v %+v", tc, r)
			}
			rec, err := s.Get(r.IDs[0])
			if err != nil {
				t.Fatal(err)
			}
			var a explore.Archive
			if err := a.Inspect(rec.Archive); err != nil || len(a.Result.Boundaries) != 0 || len(a.Result.Overrides) != 3 {
				t.Fatal(err, a.Result.Boundaries, a.Result.Overrides)
			}
			if err := (campaignOptions{}).runWorkload(s, "replay", binary, "", r.IDs[0], 42, 1, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Unannotated, fixed-depth workload. Each discovery has three useful
// suffixes. Losing a deferred discovery would force root reexecution or
// leave an incomplete 7 x 4 search.
func TestAutomaticIndependentPaths(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "paths.test")
	if out, err := exec.Command("go", "test", "-c", "-tags=pontfixture", "-o", binary, "./test_vectors/unmarked").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, kib := range []int64{65536, 1} {
		opts := campaignOptions{workers: 4, checkpointKiB: kib, fresh: true, report: filepath.Join(d, "report.json")}
		if err := opts.runWorkload(s, "campaign", binary, "^TestIndependentPaths$", "", 42, 64, time.Minute); err != nil {
			t.Fatal(err)
		}
		var r struct {
			Trials, CheckpointProbes, CoveragePromotions, PeakRetained, MultiCheckpointRounds, DiscoveriesDeferred, Resumes, BudgetEvictions int
			CheckpointBudgetKiB, PeakRetainedKiB                                                                                             int64
			IDs                                                                                                                              []string
		}
		b, err := os.ReadFile(opts.report)
		if err != nil || json.Unmarshal(b, &r) != nil || r.Trials != 28 || len(r.IDs) != 0 || r.CheckpointProbes != 6 || r.DiscoveriesDeferred == 0 ||
			r.CheckpointBudgetKiB != kib || r.PeakRetainedKiB > kib {
			t.Fatalf("%v %s", err, b)
		}
		if kib == 1 {
			if r.Resumes != 0 || r.PeakRetained != 0 || r.BudgetEvictions != 6 {
				t.Fatal(r)
			}
		} else if r.CoveragePromotions != 6 || r.Resumes != 18 || r.PeakRetained != 6 || r.MultiCheckpointRounds == 0 {
			t.Fatal(r)
		}
	}
}

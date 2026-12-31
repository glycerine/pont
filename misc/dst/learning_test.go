// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

func TestLearningReopen(t *testing.T) {
	t.Setenv("GOGC", "100")
	d := t.TempDir()
	binary := filepath.Join(d, "demo.test")
	if out, err := exec.Command("go", "test", "-c", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	open := func() *bugs.Store {
		s, err := bugs.Open(filepath.Join(d, "db"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	var id string
	run := func(name string, seed uint64, opts campaignOptions, want, saved int) {
		t.Helper()
		s := open()
		defer s.Close()
		opts.report = filepath.Join(d, "stats.json")
		if err := opts.runWorkload(s, "campaign", binary, name, "", seed, 8, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(opts.report)
		var r struct {
			TrainingLoaded, TrainingSaved, Trials, BaselineTrials int
			IDs                                                   []string
		}
		if err != nil || json.Unmarshal(data, &r) != nil || r.TrainingLoaded != want || r.TrainingSaved != saved || r.BaselineTrials != 1 {
			t.Fatal(string(data), err)
		}
		if id == "" {
			if len(r.IDs) != 1 {
				t.Fatal(r)
			}
			id = r.IDs[0]
		}
	}
	run("TestLostReply", 42, campaignOptions{}, 0, 1)
	run("TestLostReply", 43, campaignOptions{}, 1, 2)
	run("TestLostReply", 42, campaignOptions{fresh: true}, 0, 0)
	run("TestLostReply", 42, campaignOptions{policy: "fifo"}, 0, 0)
	run("TestLostReply", 42, campaignOptions{policy: "linucb"}, 0, 1)
	run("TestOrdering", 42, campaignOptions{}, 0, 7)
	run("TestLostReply", 42, campaignOptions{}, 2, 3)
	t.Run("changed settings", func(t *testing.T) {
		t.Setenv("GOGC", "115")
		run("TestLostReply", 42, campaignOptions{}, 0, 1)
	})
	s := open()
	defer s.Close()
	if err := (campaignOptions{}).runWorkload(s, "replay", binary, "", id, 42, 8, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	ids, err := s.IDs()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := s.Get(id); err != nil {
			t.Fatal(err)
		}
	}
}

// A failed harness must preserve completed findings without publishing
// the controller's pending training update.
func TestInterruptedCampaign(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "long.test")
	if out, err := exec.Command("go", "test", "-c", "-tags=pontfixture", "-o", binary, "./test_vectors/spool").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Setenv("TMPDIR", d)
	s, err := bugs.Open(filepath.Join(d, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	opts := campaignOptions{report: filepath.Join(d, "stats.json")}
	run := func() error {
		return opts.runWorkload(s, "campaign", binary, "TestLong", "", 42, 4, 30*time.Second)
	}
	t.Setenv("PONT_FIXTURE_INTERRUPT", "1")
	if err := run(); err == nil {
		t.Fatal("accepted failing harness")
	}
	paths, err := filepath.Glob(filepath.Join(d, "pont-campaign-*", "training.out"))
	if err != nil || len(paths) != 1 {
		t.Fatal("missing pending training", paths, err)
	}
	ids, err := s.IDs()
	if err != nil || len(ids) != 4 {
		t.Fatal(ids, err)
	}
	// Remove all intermediate files before replaying the imported records.
	if err := os.RemoveAll(filepath.Dir(paths[0])); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONT_FIXTURE_INTERRUPT", "")
	for _, id := range ids {
		if err := (campaignOptions{}).runWorkload(s, "replay", binary, "", id, 42, 4, 30*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(opts.report)
	var r struct{ TrainingLoaded, TrainingSaved, TraceChunks, ReusedChunks int }
	if err != nil || json.Unmarshal(b, &r) != nil || r.TrainingLoaded != 0 || r.TrainingSaved != 3 || r.TraceChunks == 0 || r.ReusedChunks == 0 {
		t.Fatal(string(b), err)
	}
}

// Exercise automatic and explicit checkpoints in the same suite. The
// second campaign reuses the first one's learning and replays serially.
func TestCooperativeLearning(t *testing.T) {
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
	options := campaignOptions{workers: 4, jobs: 2, quanta: "65536,16384", maxSqueeze: 4, report: filepath.Join(d, "report.json")}
	saved := map[string]int{}
	for round := range 2 {
		if err := options.runWorkload(s, "campaign", binary, "^Test(LostReply|Ordering)$", "", 42, 32, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(options.report)
		var results []testResult
		if err != nil || json.Unmarshal(data, &results) != nil || len(results) != 2 {
			t.Fatal(string(data), err)
		}
		for _, r := range results {
			var stats struct {
				Workers, PeakInFlight, Rounds, Trials, BaselineTrials, TrainingLoaded, TrainingSaved int
				Policies                                                                             []struct{ Trials int }
			}
			if json.Unmarshal(r.Stats, &stats) != nil || r.Error != "" || len(r.IDs) == 0 || stats.Workers != 4 || stats.PeakInFlight < 2 || stats.Rounds < 2 || stats.BaselineTrials != 2 || stats.Trials > 32 || stats.TrainingLoaded != saved[r.Test] || stats.TrainingSaved != stats.TrainingLoaded+stats.Trials-2 {
				t.Fatalf("round %d %s: %s %s", round, r.Test, r.Stats, r.Error)
			}
			n := 0
			for _, p := range stats.Policies {
				n += p.Trials
			}
			if n != stats.Trials-2 {
				t.Fatal("wrong policy credit", stats)
			}
			saved[r.Test] = stats.TrainingSaved
			if err := (campaignOptions{}).runWorkload(s, "replay", binary, "", r.IDs[0], 42, 32, 30*time.Second); err != nil {
				t.Fatal(err)
			}
		}
	}
}

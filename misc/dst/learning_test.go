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

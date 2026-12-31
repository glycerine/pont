// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"os"
	"testing"
)

func TestTrainingTransfer(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PONT_CONTROL_DIR", dir)
	build, err := executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONT_LEARNING_BUILD", build)
	a, _ := newAllocator("linucb", 42)
	var stats costStats
	h, err := a.loadTraining("one", &stats)
	if err != nil || h == nil {
		t.Fatal(err)
	}
	q := &quantumSearch{}
	choices := []Choice{{Kind: Fault, Site: 1}, {Kind: Fault, Site: 2}}
	a.observe(Result{Choices: choices, Events: []Event{{Kind: "state", Name: "phase", Value: "1"}}}, campaignTrial{parent: -1}, q)
	actions := []campaignTrial{{parent: 0, overrides: []Override{{Kind: Fault, Pick: 1}}, faultSite: 1}, {parent: 0, overrides: []Override{{Kind: Fault, Pick: 1}}, faultSite: 2}}
	for i := range 100 {
		var r Result
		if i%2 == 1 {
			r.Events = []Event{{Kind: "failure", Name: "duplicate"}}
		}
		a.observe(r, actions[i%2], q)
	}
	if err := h.save(a, &stats); err != nil || stats.TrainingSaved != trainingWindow {
		t.Fatal(stats, err)
	}
	if err := os.Rename(dir+"/training.out", dir+"/training.in"); err != nil {
		t.Fatal(err)
	}
	b, _ := newAllocator("linucb", 43)
	if _, err := b.loadTraining("one", &stats); err != nil || stats.TrainingLoaded != trainingWindow {
		t.Fatal(stats, err)
	}
	b.observe(Result{Choices: choices, Events: []Event{{Kind: "state", Name: "other", Value: "0"}, {Kind: "state", Name: "phase", Value: "1"}}}, campaignTrial{parent: -1}, q)
	if b.model.names[2][Event{Kind: "state", Name: "phase", Value: "1"}] != 1<<8 {
		t.Fatal("lost feature identity")
	}
	for i := range 25 {
		if b.choose(actions, 1, 0) != 1 {
			t.Fatal("lost named fault preference", i)
		}
	}
	for _, setup := range []string{"other", "one"} {
		if setup == "one" {
			t.Setenv("PONT_RUN", "TestFoo/Subtest")
		}
		c, _ := newAllocator("linucb", 43)
		var fresh costStats
		if _, err := c.loadTraining(setup, &fresh); err != nil || fresh.TrainingLoaded != 0 || len(c.model.faults) != 0 {
			t.Fatal("transferred across incompatible setup", err)
		}
	}
}

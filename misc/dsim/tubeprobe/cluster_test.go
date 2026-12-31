// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && (amd64 || arm64) && !cgo && synctest && goexperiment.onethread

package tubeprobe

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"testing/explore"
	"testing/synctest"
	"time"

	"github.com/glycerine/rpc25519/tube"
)

func TestCluster(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := tube.NewTubeConfigTest(3, t.Name(), true)
		if !cfg.UseSimNet || !cfg.NoDisk {
			t.Fatal("need simulated network and storage")
		}
		cluster, _, leader, initial := tube.SetupTestClusterWithCustomConfig(cfg, t, 3, 0, 0)
		defer cluster.Close()
		before := cluster.Nodes[leader].Inspect().State.CommitIndex
		synctest.Wait()
		c, err := explore.Freeze(func() {
			cluster.IsolateNode(leader)
			time.Sleep(3 * time.Second)
			observe(cluster, initial, before, "partition")
			cluster.AllHealthy(true, false)
			time.Sleep(3 * time.Second)
			observe(cluster, initial, before, "healed")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if seed, err := strconv.ParseUint(os.Getenv("GO_DSIM_SEED"), 10, 64); err == nil {
			if handled, err := c.Control(seed, "tube-isolation-v1"); handled {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		for _, plan := range [][]explore.Action{nil, {{Start: 0, Duration: 2}}} {
			rs, err := c.SearchChoices(plan, 8)
			if err != nil {
				t.Fatal(err)
			}
			var selects, timers int
			for _, d := range rs[0].Choices {
				switch d.Kind {
				case explore.Select:
					selects++
				case explore.Timer:
					timers++
				}
			}
			t.Logf("plan %v, %d branches, %d selects, %d timer ties, base %v", plan, len(rs), selects, timers, rs[0].Events)
			for _, r := range rs {
				if r.Failed() {
					t.Fatalf("plan %v override %v status %v events %v", plan, r.Overrides, r.Status, r.Events)
				}
				if err := c.Replay(r); err != nil {
					t.Fatalf("plan %v override %v: %v", plan, r.Overrides, err)
				}
			}
		}
	})
}
func observe(c *tube.TubeCluster, initial, before int64, stage string) {
	leaders := map[int64]bool{}
	var commit, term0 int64
	var name string
	for i, node := range c.Nodes {
		s := node.Inspect()
		term := s.State.CurrentTerm
		idx := s.State.CommitIndex
		explore.Always("commit never below checkpoint", idx >= before)
		if stage == "healed" {
			if i == 0 {
				commit, term0, name = idx, term, s.CurrentLeaderName
			}
			explore.Always("term, leader and commit converge", idx == commit && term == term0 && name != "" && s.CurrentLeaderName == name)
		}
		explore.Cover(fmt.Sprintf("%s %d %v %d %d %d", stage, i, s.Role, term, s.LastLogIndex, idx))
		if s.Role == tube.LEADER {
			explore.Always("one leader per term", !leaders[term])
			leaders[term] = true
			explore.Sometimes("new term", term > initial)
		}
	}
	if stage == "healed" {
		explore.Always("one leader after healing", len(leaders) == 1)
		explore.Sometimes("post-partition progress", commit > before)
	}
}

// TestRecovery snapshots a live client session with an acknowledged write.
func TestRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := tube.NewTubeConfigTest(3, t.Name(), true)
		cluster, name, leader, term := tube.SetupTestClusterWithCustomConfig(cfg, t, 3, 0, 0)
		defer cluster.Close()
		clientCfg := *cfg
		clientCfg.PeerServiceName = tube.TUBE_CLIENT
		client := tube.NewTubeNode("client710", &clientCfg)
		if err := client.InitAndStart(); err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		ctx := context.Background()
		session, _, err := client.CreateNewSession(ctx, name, cluster.Nodes[leader].URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = session.Write(ctx, "", "a", []byte("acknowledged"), 0, "", 0, false); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		before := cluster.Nodes[leader].Inspect().State.CommitIndex
		c, err := explore.Freeze(func() {
			cluster.Nodes[leader].SimCrash()
			time.Sleep(10 * time.Second)
			cluster.SimBoot(leader)
			time.Sleep(20 * time.Second)
			observe(cluster, term, before, "healed")
			read, err := session.Read(ctx, "", "a", 0)
			explore.Always("acknowledged value survives leader restart", err == nil && read != nil && string(read.Val) == "acknowledged")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		seed, _ := strconv.ParseUint(os.Getenv("GO_DSIM_SEED"), 10, 64)
		if handled, err := c.Control(seed, "tube-client-recovery-v1"); handled {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		r, err := c.RunPlan(nil)
		if err != nil || r.Failed() {
			t.Fatalf("recovery %s %v", r.Signature(), err)
		}
		if err = c.Replay(r); err != nil {
			t.Fatal(err)
		}
	})
}

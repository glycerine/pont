// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/pontexplore/bugs"
)

type campaignOptions struct {
	quantum        int
	quanta         string
	fanout         int
	policy, report string
	checkpointKiB  int64
	wall           time.Duration
}

func (options campaignOptions) runWorkload(s *bugs.Store, op, binary, test, input string, seed uint64, budget int, timeout time.Duration) error {
	if binary == "" || test == "" || budget < 1 || budget > 100000 || timeout <= 0 {
		return errors.New("supply -bin, -test, positive -timeout and -trials (1 to 100000)")
	}
	if options.quantum < 0 || uint64(options.quantum) > 1<<32-1 {
		return errors.New("-quantum must be between 0 and 4294967295")
	}
	if options.quantum != 0 && op != "record" && op != "campaign" {
		return errors.New("-quantum applies to record and campaign only, replay and reduce use the archived value")
	}
	quanta, err := explore.ParseQuanta(options.quanta)
	if err != nil {
		return err
	}
	if len(quanta) > 0 {
		if op != "campaign" || options.quantum != 0 {
			return errors.New("-quanta requires a campaign without a fixed -quantum")
		}
		if budget < len(quanta) {
			return errors.New("need at least one trial per quantum")
		}
	}
	if options.fanout < 0 || options.fanout > 100000 {
		return errors.New("-fanout must be between 0 and 100000")
	}
	if options.checkpointKiB < 0 || options.wall < 0 || options.wall >= timeout {
		return errors.New("checkpoint budget and wall duration must be nonnegative, with -wall below -timeout")
	}
	if op != "campaign" && (options.fanout != 0 || options.report != "" || options.wall != 0 || options.checkpointKiB != 0 || options.policy != "" && options.policy != "fifo") {
		return errors.New("-fanout, -policy, -checkpoint-kib, -wall and -report apply to campaigns only")
	}
	switch options.policy {
	case "", "fifo", "uniform", "coverage", "hints", "ucb", "mixed":
	default:
		return fmt.Errorf("unknown policy %q", options.policy)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "pont-campaign-*")
	if err != nil {
		return err
	}
	// Retain the spool on error so completed findings can be recovered.
	success := false
	defer func() {
		if success {
			os.RemoveAll(dir)
		} else {
			fmt.Fprintln(os.Stderr, "retained campaign files in", dir)
		}
	}()
	parent := ""
	if op == "replay" || op == "reduce" {
		var b []byte
		if len(input) == 64 {
			r, e := s.Get(input)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if e == nil {
				parent = input
				b = r.Archive
				seed = r.Seed
			}
		}
		if b == nil {
			b, err = os.ReadFile(input)
			if err != nil {
				return err
			}
		}
		var a explore.Archive
		if err = a.Inspect(b); err != nil {
			return err
		}
		seed = a.Seed
		if err = os.WriteFile(dir+"/input", b, 0600); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^"+regexp.QuoteMeta(test)+"$", "-test.timeout="+timeout.String())
	cmd.Dir = dir
	wall := ""
	if options.wall > 0 {
		wall = options.wall.String()
	}
	cmd.Env = append(os.Environ(),
		"PONT_CONTROL_DIR="+dir, "PONT_TRIALS="+strconv.Itoa(budget),
		"PONT_OPERATION="+op, "GO_DSIM_SEED="+strconv.FormatUint(seed, 10),
		"PONT_FANOUT="+strconv.Itoa(options.fanout), "PONT_POLICY="+options.policy, "PONT_CHECKPOINT_KIB="+strconv.FormatInt(options.checkpointKiB, 10),
		"PONT_QUANTUM="+strconv.Itoa(options.quantum), "PONT_QUANTA="+options.quanta, "PONT_CAMPAIGN_WALL="+wall)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stderr
	runErr := cmd.Run()
	files, err := filepath.Glob(dir + "/bug-*")
	if err != nil {
		return err
	}
	ids := []string{}
	for _, path := range files {
		if filepath.Ext(path) == ".tmp" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		id, err := s.Save(b, parent)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if runErr != nil {
		return errors.Join(ctx.Err(), runErr)
	}
	if _, err = os.Stat(dir + "/done"); err != nil {
		return errors.New("workload did not complete a Control request")
	}
	if op == "record" {
		b, err := os.ReadFile(dir + "/record")
		if err != nil {
			return err
		}
		if err = writeOutput(input, b); err != nil {
			return err
		}
	}
	if op == "campaign" {
		stats, err := os.ReadFile(dir + "/stats")
		if err != nil {
			return err
		}
		if !json.Valid(stats) {
			return errors.New("invalid campaign report")
		}
		// An older workload would silently ignore PONT_QUANTA.
		if len(quanta) > 0 {
			var report struct{ Quanta []struct{ Quantum uint32 } }
			if json.Unmarshal(stats, &report) != nil || len(report.Quanta) != len(quanta) {
				return errors.New("missing quantum statistics: rebuild the workload with this version of Pont")
			}
			for i, q := range quanta {
				if report.Quanta[i].Quantum != q {
					return errors.New("workload used different quanta than requested")
				}
			}
		}
		if options.report != "" {
			if err = writeOutput(options.report, append(stats, '\n')); err != nil {
				return err
			}
		} else {
			fmt.Fprintln(os.Stderr, string(stats))
		}
	}
	success = true
	return json.NewEncoder(os.Stdout).Encode(ids)
}

// Publish the complete artifact atomically. A failed write must leave the
// previous report or archive intact.
func writeOutput(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pontexplore-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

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

func runWorkload(s *bugs.Store, op, binary, test, input string, seed uint64, budget int, timeout time.Duration) error {
	if binary == "" || test == "" || budget < 1 || budget > 100000 || timeout <= 0 {
		return errors.New("supply -bin, -test, positive -timeout and -trials (1 to 100000)")
	}
	binary, err := filepath.Abs(binary)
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
	cmd.Env = append(os.Environ(), "PONT_CONTROL_DIR="+dir, "PONT_TRIALS="+strconv.Itoa(budget), "PONT_OPERATION="+op, "GO_DSIM_SEED="+strconv.FormatUint(seed, 10))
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
		return runErr
	}
	if _, err = os.Stat(dir + "/done"); err != nil {
		return errors.New("workload did not complete a Control request")
	}
	if op == "record" {
		b, err := os.ReadFile(dir + "/record")
		if err != nil {
			return err
		}
		if err = os.WriteFile(input, b, 0600); err != nil {
			return err
		}
	}
	success = true
	return json.NewEncoder(os.Stdout).Encode(ids)
}

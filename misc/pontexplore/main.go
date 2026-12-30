// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

// Command pontexplore manages a local Pont bug corpus.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/glycerine/pont/pontexplore/bugs"
	"os"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() (err error) {
	db := flag.String("db", "pont-bugs", "YogaDB corpus directory")
	binary := flag.String("bin", "", "workload test executable")
	test := flag.String("test", "", "exact workload test name")
	seed := flag.Uint64("seed", 42, "workload seed")
	budget := flag.Int("trials", 64, "trial budget")
	timeout := flag.Duration("timeout", time.Minute, "whole workload deadline")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		return errors.New("usage: pontexplore [-db path] list | save FILE | inspect ID | export ID FILE | archive ID FILE")
	}
	s, err := bugs.Open(*db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	switch {
	case args[0] == "campaign" && len(args) == 1:
		return runWorkload(s, args[0], *binary, *test, "", *seed, *budget, *timeout)
	case (args[0] == "record" || args[0] == "replay" || args[0] == "reduce") && len(args) == 2:
		return runWorkload(s, args[0], *binary, *test, args[1], *seed, *budget, *timeout)
	case args[0] == "list" && len(args) == 1:
		ids, err := s.IDs()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(ids)
	case args[0] == "save" && len(args) == 2:
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		id, err := s.Save(b, "")
		if err == nil {
			fmt.Println(id)
		}
		return err
	case args[0] == "inspect" && len(args) == 2:
		r, err := s.Get(args[1])
		if err != nil {
			return err
		}
		r.Archive = nil
		return json.NewEncoder(os.Stdout).Encode(r)
	case (args[0] == "archive" || args[0] == "export") && len(args) == 3:
		var b []byte
		if args[0] == "export" {
			b, err = s.Binary(args[1])
		} else {
			var r bugs.Record
			r, err = s.Get(args[1])
			b = r.Archive
		}
		if err != nil {
			return err
		}
		return os.WriteFile(args[2], b, 0600)
	}
	return errors.New("unknown command or wrong argument count")
}

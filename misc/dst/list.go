// Copyright 2026 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/glycerine/pont/dst/bugs"
)

// A panic site is relative to one executable. The same assertion can also
// be used by unrelated tests in that executable.
type failureKey struct {
	signature, setup, executable string
}

func keyOf(r bugs.Record) failureKey {
	return failureKey{r.Signature, r.Setup, r.Executable}
}

type failureGroup struct {
	failureKey
	count uint64
	seed  uint64
	id    string
}

func listIDs(w io.Writer, s *bugs.Store, member string) error {
	if member == "" {
		ids, err := s.IDs()
		if err != nil {
			return err
		}
		return json.NewEncoder(w).Encode(ids)
	}
	r, err := s.Get(member)
	if err != nil {
		return fmt.Errorf("finding %q: %w", member, err)
	}
	key := keyOf(r)
	var ids []string
	err = s.WalkMetadata(func(id string, r bugs.Record) {
		if keyOf(r) == key {
			ids = append(ids, id)
		}
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(ids)
}

func listFindings(w io.Writer, s *bugs.Store) error {
	groups := make(map[failureKey]*failureGroup)
	var total uint64
	err := s.WalkMetadata(func(id string, r bugs.Record) {
		k := keyOf(r)
		g := groups[k]
		if g == nil {
			g = &failureGroup{failureKey: k}
			groups[k] = g
		}
		// IDs arrive in order, breaking ties between records at the same seed.
		if g.count == 0 || r.Seed < g.seed {
			g.seed, g.id = r.Seed, id
		}
		g.count++
		total++
	})
	if err != nil {
		return err
	}
	if total == 0 {
		_, err := fmt.Fprintln(w, "No saved findings.")
		return err
	}
	ordered := slices.SortedFunc(maps.Values(groups), func(a, b *failureGroup) int {
		return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.signature, b.signature),
			cmp.Compare(a.setup, b.setup), cmp.Compare(a.executable, b.executable))
	})
	if _, err := fmt.Fprintf(w, "Findings %s    Failure groups %s\n", formatCount(total), formatCount(uint64(len(groups)))); err != nil {
		return err
	}
	for _, g := range ordered {
		label, setup := "Setup", g.setup
		if name, ok := strings.CutPrefix(setup, "go-test-v1/"); ok {
			label, setup = "Test", name
		}
		if _, err := fmt.Fprintf(w, "\nCount %s    Signature %s\n  %s %s    Binary %.12s    Example seed %d\n  ID %s\n",
			formatCount(g.count), g.signature, label, listLabel(setup), g.executable, g.seed, g.id); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(w, "\nUse 'dst list ID' for all IDs in a group or 'dst inspect ID' for one finding.")
	return err
}

// Explicit checkpoint setup identifiers may contain arbitrary bytes.
func listLabel(s string) string {
	for _, r := range s {
		if !strconv.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}

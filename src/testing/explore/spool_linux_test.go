// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSharedSpool(t *testing.T) {
	s := traceSpool{dir: t.TempDir()}
	r := Result{Events: []Event{{Kind: "failure", Name: "commit"}}, Blocks: []uint64{5, 17, 90, 1 << 49, 1<<49 + 1}}
	for i := range 8000 {
		r.Trace = append(r.Trace, 2, 3, 3, uint64(i+4))
	}
	r.Choices = []Choice{{Kind: Fault, Position: 7, Site: 4, Candidates: []uint64{0, 1}}}
	blocks := slices.Clone(r.Blocks)
	var paths []string
	var want [][]byte
	for i := range 2 {
		r.Trace[len(r.Trace)-1]++
		a := Archive{Setup: "prefix", Seed: 42, Result: r}
		data, err := a.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, data)
		b, err := s.append(a)
		if err != nil || !bytes.HasPrefix(b, []byte(spoolHeader)) || !slices.Equal(r.Blocks, blocks) {
			t.Fatal(err)
		}
		path := filepath.Join(s.dir, []string{"first", "second"}[i])
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if s.reused < 1 {
		t.Fatal("no prefix sharing")
	}
	for i, path := range paths {
		b, err := ReadFinding(path)
		if err != nil || !bytes.Equal(b, want[i]) {
			t.Fatal("changed archive", err)
		}
	}
	chunks := filepath.Join(s.dir, chunkFile)
	info, err := os.Stat(chunks)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(chunks, info.Size()-1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFinding(paths[1]); err == nil {
		t.Fatal("accepted truncated tail")
	}
	if b, err := ReadFinding(paths[0]); err != nil || !bytes.Equal(b, want[0]) {
		t.Fatal("damaged earlier finding", err)
	}
}

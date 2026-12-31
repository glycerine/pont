// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bugs

import (
	"bytes"
	"math/rand"
	"path/filepath"
	"testing"
	"testing/explore"
)

func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corpus")
	open := func() *Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if ids, err := s.IDs(); err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("empty corpus: %#v, %v", ids, err)
	}
	a := explore.Archive{Seed: ^uint64(0), Setup: "round-trip\x00α", Result: explore.Result{Events: []explore.Event{{Kind: "failure", Name: "lost update"}}}}
	rng := rand.New(rand.NewSource(1))
	for range 12000 {
		a.Result.Trace = append(a.Result.Trace, 2, 5, 5, rng.Uint64())
	}
	artifact, err := a.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Save(artifact, "")
	if err != nil {
		t.Fatal(err)
	}
	original, err := s.Binary(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	after, err := s.Binary(id)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("binary changed", err)
	}
	got, err := s.Get(id)
	if err != nil || !bytes.Equal(got.Archive, artifact) || got.Seed != a.Seed || got.Setup != a.Setup {
		t.Fatal("archive changed", err)
	}
	var decoded explore.Archive
	if err := decoded.UnmarshalBinary(got.Archive); err != nil {
		t.Fatal(err)
	}
	again, err := s.Save(artifact, "")
	if err != nil || again != id {
		t.Fatal("duplicate", err)
	}
	child, err := s.Save(artifact, id)
	if err != nil || child == id {
		t.Fatal("child", err)
	}
	ids, err := s.IDs()
	if err != nil || len(ids) != 2 {
		t.Fatal(ids, err)
	}
	if _, err := s.Save(artifact[:len(artifact)-1], ""); err == nil {
		t.Fatal("accepted truncated archive")
	}
	t.Logf("retrieved %d unchanged Greenpack bytes, ID %s", len(after), id)
}

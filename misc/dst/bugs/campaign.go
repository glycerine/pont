// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package bugs

import "testing/explore"

// Capture writes a failed branch before the controller starts its next trial.
// Call from the controller with a Store opened after Freeze.
func (s *Store) Capture(seed uint64, setup string, r explore.Result) (string, error) {
	if !r.Failed() {
		return "", nil
	}
	b, err := (explore.Archive{Seed: seed, Setup: setup, Result: r}).MarshalBinary()
	if err != nil {
		return "", err
	}
	return s.Save(b, "")
}

// Verify validates the workload identity and reruns the stored failure.
func (s *Store) Verify(c *explore.Checkpoint, id string, seed uint64, setup string) error {
	a, err := s.loadArchive(id, seed, setup)
	if err != nil {
		return err
	}
	return c.Replay(a.Result)
}

func (s *Store) loadArchive(id string, seed uint64, setup string) (explore.Archive, error) {
	var a explore.Archive
	r, err := s.Get(id)
	if err != nil {
		return a, err
	}
	if err = a.Inspect(r.Archive); err != nil {
		return a, err
	}
	return a, a.Validate(seed, setup)
}

// Reduce saves a verified minimized failure with a link to its original.
func (s *Store) Reduce(c *explore.Checkpoint, id string, seed uint64, setup string, budget int) (string, error) {
	a, err := s.loadArchive(id, seed, setup)
	if err != nil {
		return "", err
	}
	a.Result, err = c.Minimize(a.Result, budget)
	if err != nil {
		return "", err
	}
	b, err := a.MarshalBinary()
	if err != nil {
		return "", err
	}
	return s.Save(b, id)
}

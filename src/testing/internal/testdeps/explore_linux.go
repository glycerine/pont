// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package testdeps

import "testing/explore"

// Keep the fork controller and its dependencies out of package testing.
func (TestDeps) ExploreTest(name string, run func() (ok, skipped bool)) (bool, error) {
	return explore.ControlTest(name, run)
}

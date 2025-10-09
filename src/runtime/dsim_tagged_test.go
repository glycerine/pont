// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread && synctest

package runtime_test

import "testing"

// A tagged simulation test should replay in fresh processes even when
// the test runner does not supply GO_DSIM_SEED.
func TestDsimTaggedBubbleReplay(t *testing.T) {
	checkDsimProcessReplay(t, true)
}

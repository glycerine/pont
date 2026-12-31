// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build pontfixture

package spool

import (
	"os"
	"testing"
	"testing/explore"
)

func TestMain(m *testing.M) {
	status := m.Run()
	if os.Getenv("PONT_OPERATION") == "campaign" && os.Getenv("PONT_FIXTURE_INTERRUPT") == "1" {
		os.Exit(3)
	}
	os.Exit(status)
}

func TestLong(t *testing.T) {
	for range 1200 {
		explore.Buggify("drop")
	}
	t.Error("large finding")
}

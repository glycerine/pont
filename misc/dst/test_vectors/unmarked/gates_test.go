// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build pontfixture

package unmarked

import (
	"reflect"
	"testing"
)

func TestGates(t *testing.T) {
	if crossed() {
		t.Error("crossed all three gates")
	}
}

// TestRareChoices exposes one new select at a time. There is no
// application code to instrument with Go coverage in this test.
func TestRareChoices(t *testing.T) {
	c := make(chan struct{})
	close(c)
	cases := make([]reflect.SelectCase, 1000)
	for i := range cases {
		cases[i] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(c)}
	}
	for _, want := range []int{817, 306, 591} {
		if chosen, _, _ := reflect.Select(cases); chosen != want {
			return
		}
	}
	t.Error("crossed all three gates")
}

func TestIndependentPaths(t *testing.T) {
	if n := independentPaths(); n < 0 || n >= 28 {
		t.Errorf("invalid path %d", n)
	}
}

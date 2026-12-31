// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package demo

import (
	"reflect"
	"testing"
	"testing/explore"
)

// TestThreeRareEvents plants a failure behind three successive 1-in-1000
// choices. Every receive is ready. The test sees the chosen case index,
// while the explorer sees only a select and the reported milestones.
func TestThreeRareEvents(t *testing.T) {
	ch := make(chan struct{})
	close(ch)
	cases := make([]reflect.SelectCase, 1000)
	for i := range cases {
		cases[i] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(ch)}
	}
	for stage, want := range []int{817, 306, 591} {
		chosen, _, _ := reflect.Select(cases)
		if chosen != want {
			return
		}
		switch stage {
		case 0:
			explore.Sometimes("first gate open", true)
			explore.Boundary()
		case 1:
			explore.Sometimes("second gate open", true)
			explore.Boundary()
		case 2:
			explore.Always("third gate stays closed", false)
		}
	}
}

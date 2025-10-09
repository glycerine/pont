// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package context

import (
	"cmp"
	"runtime"
	"slices"
	"sync/atomic"
)

// Record registration order even before ResetDsimSeed can enable simulation.
// Only relative order among live siblings matters. Removing a child deletes
// its entry as usual, without retaining a separate list of stopped callbacks.
type childOrder uint64

var childSequence atomic.Uint64

func nextChildOrder() childOrder { return childOrder(childSequence.Add(1)) }

func orderedChildren(children map[canceler]childOrder) []canceler {
	if len(children) < 2 || !runtime.InSimulationMode() {
		return nil
	}
	// Child pointers are allocation-dependent even with a fixed map seed.
	ordered := make([]canceler, 0, len(children))
	for child := range children {
		ordered = append(ordered, child)
	}
	slices.SortFunc(ordered, func(a, b canceler) int { return cmp.Compare(children[a], children[b]) })
	return ordered
}

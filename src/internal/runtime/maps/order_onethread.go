// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package maps

import (
	"internal/abi"
	"internal/runtime/atomic"
)

// A single source of stamps avoids changing the compiler-visible map header.
// Only their relative order within one map is observable. Gaps from unrelated
// allocations, clear, or other maps do not enter the permutation.
var insertionClock atomic.Uint64

type tableOrder struct{ stamps []uint64 }

func (t *table) initOrder(typ *abi.MapType) {
	if trackOrder(typ) {
		t.stamps = make([]uint64, t.capacity)
	}
}

func (t *table) cloneOrder() {
	if t.stamps != nil {
		t.stamps = append([]uint64(nil), t.stamps...)
	}
}

// Small maps use physical slot order. Their stamps precede all subsequent
// writes after promotion to a table.
func (t *table) stamp(index uint64) uint64 {
	if t == nil {
		return index + 1
	}
	if t.stamps == nil {
		return 0
	}
	return t.stamps[index]
}

func (t *table) record(typ *abi.MapType, g groupReference, i uintptr, stamp uint64) {
	if t.stamps == nil {
		return
	}
	if stamp == 0 {
		stamp = insertionClock.Add(1) + abi.MapGroupSlots
	}
	group := (uintptr(g.data) - uintptr(t.groups.data)) / typ.GroupSize
	t.stamps[group*abi.MapGroupSlots+i] = stamp
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package maps

import (
	"internal/abi"
	"internal/runtime/atomic"
	"unsafe"
)

// A single source of stamps avoids changing the compiler-visible map header.
// Only their relative order within one map is observable. Gaps from unrelated
// allocations, clear, or other maps do not enter the permutation.
var insertionClock atomic.Uint64

type tableOrder struct{ stamps []uint64 }

type tableBlock[A any] struct {
	t     table
	order A
}

// Combine the metadata and stamps in one GC-visible allocation. Tables
// have power-of-two capacities from abi.MapGroupSlots to maxTableCapacity.
func newTableStorage(capacity uint64) *table {
	switch capacity {
	case 8:
		block := new(tableBlock[[8]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 16:
		block := new(tableBlock[[16]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 32:
		block := new(tableBlock[[32]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 64:
		block := new(tableBlock[[64]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 128:
		block := new(tableBlock[[128]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 256:
		block := new(tableBlock[[256]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 512:
		block := new(tableBlock[[512]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	case 1024:
		block := new(tableBlock[[1024]uint64])
		block.t.stamps = block.order[:]
		return &block.t
	default:
		panic("invalid map table capacity")
	}
}

func (t *table) copyOrder(src *table) { copy(t.stamps, src.stamps) }

// Small maps use physical slot order. Their stamps precede all subsequent
// writes after promotion to a table.
func (t *table) stamp(index uint64) uint64 {
	if t == nil {
		return index + 1
	}
	return t.stamps[index]
}

func (t *table) record(typ *abi.MapType, g groupReference, i uintptr, stamp uint64) {
	if stamp == 0 {
		stamp = insertionClock.Add(1) + abi.MapGroupSlots
	}
	group := (uintptr(g.data) - uintptr(t.groups.data)) / typ.GroupSize
	t.stamps[group*abi.MapGroupSlots+i] = stamp
}

// SimulationHash uses the portable 64-bit map hash with fixed mixing
// constants (hex digits of pi) and the caller's simulation seed. Keep
// process hash keys intact for built-in maps and host maphash seeds.
func SimulationHash(p unsafe.Pointer, seed, size uintptr) uintptr {
	return memHashWithKey(p, seed, size, &simulationHashKey)
}

var simulationHashKey = [4]uintptr{0x243f6a8885a308d3, 0x13198a2e03707344, 0xa4093822299f31d0, 0x082efa98ec4e6c89}

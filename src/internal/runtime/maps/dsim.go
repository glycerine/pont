// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package maps

import (
	"internal/abi"
	"unsafe"
)

// When simulation begins after startup, even new maps use the process's
// original hash functions. Replacing those would break existing lookups.
// Use ordered key snapshots only in that mode.
var lateSimulation bool

// EnableLateSimulation is called by runtime with the world stopped.
func EnableLateSimulation() { lateSimulation = true }

// LateSimulation reports whether map layout depends on pre-simulation state.
func LateSimulation() bool { return lateSimulation }

// A distinct directory index lets us reuse the iterator's GC-visible group
// pointer for the snapshot, preserving the compiler's iterator layout.
const snapshotDir = -2

func (it *Iter) snapshotKeys() {
	k := it.typ.Key
	switch k.Kind() {
	case abi.Interface:
		if k.InterfaceType().NumMethod() == 0 {
			keys := copyKeys[any](it)
			if SortSimulationKeys(keys) {
				useSnapshot(it, keys)
			}
		}
	case abi.String:
		snapshot[string](it)
	case abi.Int, abi.Int8, abi.Int16, abi.Int32, abi.Int64, abi.Uint, abi.Uint8, abi.Uint16, abi.Uint32, abi.Uint64, abi.Uintptr:
		switch k.Size_ {
		case 1:
			snapshot[uint8](it)
		case 2:
			snapshot[uint16](it)
		case 4:
			snapshot[uint32](it)
		case 8:
			snapshot[uint64](it)
		}
	}
}

type simulationKey interface {
	uint8 | uint16 | uint32 | uint64 | string
}

// Copy keys, not pointers to slots that can be reused after deletion.
// Integer ordering uses the unsigned bit pattern, including for named types.
func copyKeys[K any](it *Iter) []K {
	keys := make([]K, 0, it.m.used)
	scan := *it
	for scan.Next(); scan.key != nil; scan.Next() {
		keys = append(keys, *(*K)(scan.key))
	}
	return keys
}

func snapshot[K simulationKey](it *Iter) {
	keys := copyKeys[K](it)
	sortKeys(keys, func(a, b K) bool { return a < b })
	useSnapshot(it, keys)
}

func useSnapshot[K any](it *Iter, keys []K) {
	it.dirIdx = snapshotDir
	it.group.data = unsafe.Pointer(unsafe.SliceData(keys))
	it.dirOffset = uint64(len(keys))
}

func (it *Iter) nextSnapshot() {
	for it.entryIdx < it.dirOffset {
		k := add(it.group.data, uintptr(it.entryIdx)*it.typ.Key.Size_)
		it.entryIdx++
		if key, elem, ok := it.m.getWithKey(it.typ, k); ok {
			it.key, it.elem = key, elem
			return
		}
	}
	it.key, it.elem, it.group.data = nil, nil, nil
}

// SortSimulationKeys orders a homogeneous slice of boxed integer or string
// keys for sync.Map.Range and maps keyed by empty interfaces. Return false
// for unsupported keys so Range can use its native traversal.
func SortSimulationKeys(keys []any) bool {
	if len(keys) < 2 {
		return false
	}
	t := abi.TypeOf(keys[0])
	if t == nil {
		return false
	}
	for _, k := range keys[1:] {
		if abi.TypeOf(k) != t {
			return false
		}
	}
	switch t.Kind() {
	case abi.String:
		sortBoxed[string](keys)
	case abi.Int, abi.Int8, abi.Int16, abi.Int32, abi.Int64, abi.Uint, abi.Uint8, abi.Uint16, abi.Uint32, abi.Uint64, abi.Uintptr:
		switch t.Size_ {
		case 1:
			sortBoxed[uint8](keys)
		case 2:
			sortBoxed[uint16](keys)
		case 4:
			sortBoxed[uint32](keys)
		case 8:
			sortBoxed[uint64](keys)
		}
	default:
		return false
	}
	return true
}

func sortBoxed[K simulationKey](keys []any) {
	sortKeys(keys, func(a, b any) bool {
		x := (*abi.EmptyInterface)(unsafe.Pointer(&a)).Data
		y := (*abi.EmptyInterface)(unsafe.Pointer(&b)).Data
		return *(*K)(x) < *(*K)(y)
	})
}

// In-place heapsort. The runtime cannot import slices.
func sortKeys[K any](keys []K, less func(K, K) bool) {
	sift := func(root, end int) {
		for root < end/2 {
			child := root*2 + 1
			if child+1 < end && less(keys[child], keys[child+1]) {
				child++
			}
			if !less(keys[root], keys[child]) {
				break
			}
			keys[root], keys[child] = keys[child], keys[root]
			root = child
		}
	}
	for i := len(keys)/2 - 1; i >= 0; i-- {
		sift(i, len(keys))
	}
	for i := len(keys) - 1; i > 0; i-- {
		keys[0], keys[i] = keys[i], keys[0]
		sift(0, i)
	}
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package maps

import (
	"internal/abi"
	"internal/goexperiment"
	"unsafe"
)

// SimulationTypeHash is provided by the single-thread runtime. User
// maphash NaNs draw separately from internal table operations.
//
//go:linkname SimulationTypeHash
//go:noescape
func SimulationTypeHash(t *abi.Type, p unsafe.Pointer, h uintptr, user bool) uintptr

// SimulationHasher supplies a typed hash for simulated hash tries.
// Install it once per trie so lookups can cross simulation boundaries.
func SimulationHasher[K comparable](p unsafe.Pointer, h uintptr) uintptr {
	return SimulationTypeHash(abi.TypeFor[K](), p, h, false)
}

//go:linkname inBubble
func inBubble() bool

// Replay reports whether the current goroutine uses simulation map order.
func Replay() bool {
	return simulationMode || goexperiment.BubbleReplay && inBubble()
}

// Pont reserves a zero seed for the simulation hash. Select it at the
// first insertion, including for compiler-created stack maps. Existing
// entries must retain their original hash function across late resets,
// bubble boundaries, growth and cloning.
func (m *Map) prepareHash() {
	if goexperiment.Onethread && m.used == 0 && Replay() {
		m.seed = 0
	}
}

func (m *Map) hashKey(typ *abi.MapType, key unsafe.Pointer) uintptr {
	if goexperiment.Onethread && m.seed == 0 {
		return SimulationTypeHash(typ.Key, key, 0, false)
	}
	return typ.Hasher(key, m.seed)
}

//go:linkname traversalRand
func traversalRand() uint64

// Shuffle only after restoring insertion order, never using the absolute
// stamp or an address as a random input. Keep this stream independent of
// scheduler, timer, select, and application draws.
func permute[E any](entries []E) {
	for i := len(entries) - 1; i > 0; i-- {
		n := uint64(i + 1)
		x := traversalRand()
		for x < -n%n {
			x = traversalRand()
		}
		j := x % n
		entries[i], entries[j] = entries[j], entries[i]
	}
}

// Use a distinct directory index to reuse the GC-visible group pointer
// for the snapshot without changing the compiler-visible iterator layout.
const entrySnapshotDir = -2

type snapshotEntry struct {
	stamp uint64
	key   unsafe.Pointer
	value unsafe.Pointer // retained only for keys containing NaN
}

func (it *Iter) snapshotEntries() {
	kt, et := it.typ.Key, it.typ.Elem
	entries := make([]snapshotEntry, 0, it.m.used)
	keys := newarray(kt, int(it.m.used))
	scan := *it
	for scan.Next(); scan.key != nil; scan.Next() {
		// Replay scans have zero entry offset. Next leaves entryIdx one
		// past the slot it returned, including after skipping empty slots.
		e := snapshotEntry{key: add(keys, uintptr(len(entries))*kt.Size_), stamp: scan.tab.stamp(scan.entryIdx - 1)}
		typedmemmove(kt, e.key, scan.key)
		if !kt.Equal(e.key, e.key) {
			// Non-reflexive keys cannot be looked up again, even with identical bits.
			e.value = newobject(et)
			typedmemmove(et, e.value, scan.elem)
		}
		entries = append(entries, e)
	}
	sortKeys(entries, func(a, b snapshotEntry) bool { return a.stamp < b.stamp })
	permute(entries)
	it.dirIdx = entrySnapshotDir
	it.group.data = unsafe.Pointer(unsafe.SliceData(entries))
	it.dirOffset = uint64(len(entries))
}

func (it *Iter) nextEntrySnapshot() {
	entries := unsafe.Slice((*snapshotEntry)(it.group.data), int(it.dirOffset))
	for it.entryIdx < it.dirOffset && it.clearSeq == it.m.clearSeq {
		e := entries[it.entryIdx]
		it.entryIdx++
		if e.value != nil {
			it.key, it.elem = e.key, e.value
			return
		}
		if key, elem, ok := it.m.getWithKey(it.typ, e.key); ok {
			it.key, it.elem = key, elem
			return
		}
	}
	it.key, it.elem, it.group.data = nil, nil, nil
	it.dirOffset = 0
}

// SimulationEntry captures a key and value seen by sync.Map.Range.
type SimulationEntry struct {
	Key, Value any
	Stamp      uint64
}

// SortSimulationEntries applies the same seeded shuffle as built-in maps.
func SortSimulationEntries(entries []SimulationEntry) {
	sortKeys(entries, func(a, b SimulationEntry) bool { return a.Stamp < b.Stamp })
	permute(entries)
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

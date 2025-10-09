// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package maps

import (
	"internal/abi"
	"internal/goexperiment"
	"unsafe"
)

// When simulation begins after startup, even new maps use the process's
// original hash functions. Replacing those would break existing lookups.
// Even startup-seeded maps can have address-dependent or NaN keys.
var lateSimulation bool

// EnableLateSimulation is called by runtime with the world stopped.
func EnableLateSimulation() { lateSimulation = true }

//go:linkname inBubble
func inBubble() bool

// LateSimulation reports whether map layout depends on pre-simulation state.
func LateSimulation() bool {
	// Unseeded bubbles keep the process hash keys. Even maps created
	// inside such a bubble need the late-simulation snapshot.
	return lateSimulation || goexperiment.BubbleReplay && !simulationMode && inBubble()
}

// StartupSimulation reports whether simulation began before map initialization.
func StartupSimulation() bool { return simulationMode && !lateSimulation }

// LayoutSensitive reports whether a boxed key can depend on heap addresses
// or random placement of non-reflexive keys.
func LayoutSensitive(key any) bool { return identityType(abi.TypeOf(key)) || key != key }

// A distinct directory index lets us reuse the iterator's GC-visible group
// pointer for the snapshot, preserving the compiler's iterator layout.
const snapshotDir = -2

func (it *Iter) snapshotKeys() {
	k := it.typ.Key
	if !LateSimulation() && !identityType(k) && !it.hasLayoutSensitiveKey() {
		return
	}
	switch k.Kind() {
	case abi.Pointer, abi.UnsafePointer, abi.Chan, abi.Array, abi.Struct, abi.Float32, abi.Float64, abi.Complex64, abi.Complex128, abi.Interface:
		it.snapshotEntries()
	case abi.Bool:
		snapshot[uint8](it)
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

// Keep ordinary startup-seeded maps on the native iteration path. Only
// inspect entries if their type can actually contain a NaN or boxed key.
func (it *Iter) hasLayoutSensitiveKey() bool {
	k := it.typ.Key
	if !mayContainNaN(k) {
		return false
	}
	emptyInterface := k.Kind() == abi.Interface && k.InterfaceType().NumMethod() == 0
	scan := *it
	for scan.Next(); scan.key != nil; scan.Next() {
		if emptyInterface && identityType(abi.TypeOf(*(*any)(scan.key))) {
			return true
		}
		if !k.Equal(scan.key, scan.key) {
			return true
		}
	}
	return false
}

func mayContainNaN(t *abi.Type) bool {
	switch t.Kind() {
	case abi.Interface, abi.Float32, abi.Float64, abi.Complex64, abi.Complex128:
		return true
	case abi.Array:
		return mayContainNaN(t.ArrayType().Elem)
	case abi.Struct:
		for _, f := range t.StructType().Fields {
			if !f.Name.IsBlank() && mayContainNaN(f.Typ) {
				return true
			}
		}
	}
	return false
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

// Keys containing a NaN cannot be retrieved again, even with an identical
// bit pattern. They can only disappear on clear, so preserve their values
// and use those values to break ties between repeated NaN keys.
type snapshotEntry struct {
	key   unsafe.Pointer
	value unsafe.Pointer // sorting token for identity keys, retained value for NaNs
}

const entrySnapshotDir = -3

// Pointer and channel addresses are process-specific. Where the map
// associates each such key with a distinct stable value, use that value
// as its sorting token. Never inspect memory through a user pointer.
func identityType(t *abi.Type) bool {
	return t != nil && (t.Kind() == abi.Pointer || t.Kind() == abi.UnsafePointer || t.Kind() == abi.Chan)
}

func (it *Iter) snapshotEntries() {
	kt, et := it.typ.Key, it.typ.Elem
	identity := identityType(kt)
	if identity && et.Kind() != abi.Interface && !orderedType(et) {
		return
	}
	if kt.Kind() != abi.Interface && !identity && !orderedType(kt) {
		return
	}
	if kt.Kind() == abi.Interface && kt.InterfaceType().NumMethod() != 0 {
		return
	}
	entries := make([]snapshotEntry, 0, it.m.used)
	keys := newarray(kt, int(it.m.used))
	identities := 0
	scan := *it
	for scan.Next(); scan.key != nil; scan.Next() {
		if kt.Kind() == abi.Interface {
			boxed := *(*any)(scan.key)
			identity = identityType(abi.TypeOf(boxed))
			if !identity && !orderedBox(boxed) {
				return
			}
		}
		e := snapshotEntry{key: add(keys, uintptr(len(entries))*kt.Size_)}
		typedmemmove(kt, e.key, scan.key)
		if identity || !kt.Equal(e.key, e.key) {
			if !orderedValue(et, scan.elem) {
				return
			}
			e.value = newobject(et)
			typedmemmove(et, e.value, scan.elem)
		}
		entries = append(entries, e)
		if identity {
			entries[identities], entries[len(entries)-1] = e, entries[identities]
			identities++
		}
	}
	if identities > 0 {
		ids := entries[:identities]
		sortKeys(ids, func(a, b snapshotEntry) bool { return compareValue(et, a.value, b.value) < 0 })
		for i := 1; i < len(ids); i++ {
			if compareValue(et, ids[i-1].value, ids[i].value) == 0 {
				return
			}
		}
		// Ordinary lookups must observe updates and deletes after sorting.
		for i := range ids {
			ids[i].value = nil
		}
	}
	sortKeys(entries[identities:], func(a, b snapshotEntry) bool {
		if c := compareValue(kt, a.key, b.key); c != 0 {
			return c < 0
		}
		return a.value != nil && b.value != nil && compareValue(et, a.value, b.value) < 0
	})
	useSnapshot(it, entries)
	it.dirIdx = entrySnapshotDir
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
type SimulationEntry struct{ Key, Value any }

// SortSimulationEntries reports false if native iteration is needed.
func SortSimulationEntries(entries []SimulationEntry) bool {
	identities := 0
	for i, e := range entries {
		if identityType(abi.TypeOf(e.Key)) {
			if !orderedBox(e.Value) {
				return false
			}
			entries[i], entries[identities] = entries[identities], e
			identities++
			continue
		}
		if !orderedBox(e.Key) {
			return false
		}
		if e.Key == e.Key {
			entries[i].Value = nil // reload ordinary values during Range
		} else if !orderedBox(e.Value) {
			return false
		}
	}
	ids := entries[:identities]
	sortKeys(ids, func(a, b SimulationEntry) bool { return compareBox(a.Value, b.Value) < 0 })
	for i := 1; i < len(ids); i++ {
		if compareBox(ids[i-1].Value, ids[i].Value) == 0 {
			return false
		}
	}
	for i := range ids {
		ids[i].Value = nil
	}
	sortKeys(entries[identities:], func(a, b SimulationEntry) bool {
		if c := compareBox(a.Key, b.Key); c != 0 {
			return c < 0
		}
		return compareBox(a.Value, b.Value) < 0
	})
	return true
}

func orderedBox(v any) bool {
	t := abi.TypeOf(v)
	return t == nil || (!t.IsDirectIface() && orderedType(t))
}

func orderedValue(t *abi.Type, p unsafe.Pointer) bool {
	if t.Kind() == abi.Interface {
		return t.InterfaceType().NumMethod() == 0 && orderedBox(*(*any)(p))
	}
	return orderedType(t)
}

// Only inspect declared fields. Padding, pointer addresses and the
// contents of blank fields are not part of Go value equality.
func orderedType(t *abi.Type) bool {
	switch t.Kind() {
	case abi.Bool, abi.Int, abi.Int8, abi.Int16, abi.Int32, abi.Int64,
		abi.Uint, abi.Uint8, abi.Uint16, abi.Uint32, abi.Uint64, abi.Uintptr, abi.String,
		abi.Float32, abi.Float64, abi.Complex64, abi.Complex128:
		return true
	case abi.Array:
		return orderedType(t.ArrayType().Elem)
	case abi.Struct:
		for _, f := range t.StructType().Fields {
			if !f.Name.IsBlank() && !orderedType(f.Typ) {
				return false
			}
		}
		return true
	}
	return false
}

func compareBox(a, b any) int {
	x, y := (*abi.EmptyInterface)(unsafe.Pointer(&a)), (*abi.EmptyInterface)(unsafe.Pointer(&b))
	t, u := x.Type, y.Type
	if t != u {
		if t == nil {
			return -1
		}
		if u == nil {
			return 1
		}
		// Type hashes are compiler metadata, independent of the process's map seed.
		if t.Kind() != u.Kind() {
			return compareScalar(uint8(t.Kind()), uint8(u.Kind()))
		}
		if t.Hash != u.Hash {
			return compareScalar(t.Hash, u.Hash)
		}
		if c := compareScalar(typeString(t), typeString(u)); c != 0 {
			return c
		}
	}
	if t == nil {
		return 0
	}
	return compareValue(t, x.Data, y.Data)
}

func compareScalar[K simulationKey](a, b K) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// Compare floating-point components by bits for a total order including
// NaNs. Compare each complex component separately, in real/imaginary order.
func compareValue(t *abi.Type, p, q unsafe.Pointer) int {
	if t.Size_ == 0 {
		return 0
	}
	switch t.Kind() {
	case abi.Interface:
		return compareBox(*(*any)(p), *(*any)(q))
	case abi.String:
		return compareScalar(*(*string)(p), *(*string)(q))
	case abi.Array:
		a := t.ArrayType()
		for i := range a.Len {
			off := i * a.Elem.Size_
			if c := compareValue(a.Elem, add(p, off), add(q, off)); c != 0 {
				return c
			}
		}
		return 0
	case abi.Struct:
		for _, f := range t.StructType().Fields {
			if f.Name.IsBlank() {
				continue
			}
			if c := compareValue(f.Typ, add(p, f.Offset), add(q, f.Offset)); c != 0 {
				return c
			}
		}
		return 0
	case abi.Complex64:
		if c := compareScalar(*(*uint32)(p), *(*uint32)(q)); c != 0 {
			return c
		}
		return compareScalar(*(*uint32)(add(p, 4)), *(*uint32)(add(q, 4)))
	case abi.Complex128:
		if c := compareScalar(*(*uint64)(p), *(*uint64)(q)); c != 0 {
			return c
		}
		return compareScalar(*(*uint64)(add(p, 8)), *(*uint64)(add(q, 8)))
	}
	switch t.Size_ {
	case 1:
		return compareScalar(*(*uint8)(p), *(*uint8)(q))
	case 2:
		return compareScalar(*(*uint16)(p), *(*uint16)(q))
	case 4:
		return compareScalar(*(*uint32)(p), *(*uint32)(q))
	default:
		return compareScalar(*(*uint64)(p), *(*uint64)(q))
	}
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

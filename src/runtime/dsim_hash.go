// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package runtime

import (
	"internal/abi"
	"internal/runtime/maps"
	"unsafe"
)

// simulationTypeHash mirrors typehash for simulation maps and maphash.
// Compiler-generated map hashers use process keys chosen before a late
// reset, so they cannot be used to replay application routing decisions.
//
//go:linkname simulationTypeHash internal/runtime/maps.SimulationTypeHash
func simulationTypeHash(t *_type, p unsafe.Pointer, h uintptr, user bool) uintptr {
	if t.TFlag&abi.TFlagRegularMemory != 0 && !t.Pointers() {
		return maps.SimulationHash(p, h, t.Size_)
	}
	switch t.Kind() {
	case abi.Chan:
		c := *(**hchan)(p)
		var id uintptr
		if c != nil {
			id = c.determkey
			if c.bubble != nil {
				id = uintptr(c.bubbleSeq)
			}
		}
		return maps.SimulationHash(unsafe.Pointer(&id), h, unsafe.Sizeof(id))
	case abi.Pointer, abi.UnsafePointer:
		// PIE relocates the executable, including globals such as
		// time.Local. Use the offset within this image. Never read the
		// target of a user pointer. Heap addresses retain their identity.
		addr := *(*uintptr)(p)
		if addr >= firstmoduledata.text && addr < firstmoduledata.end {
			addr -= firstmoduledata.text
		}
		return maps.SimulationHash(unsafe.Pointer(&addr), h, unsafe.Sizeof(addr))
	case abi.Float32:
		f := *(*float32)(p)
		if f == 0 {
			return c1 * (c0 ^ h)
		}
		if f != f {
			if user {
				return uintptr(maphashRand())
			}
			return uintptr(rand())
		}
		return maps.SimulationHash(p, h, 4)
	case abi.Float64:
		f := *(*float64)(p)
		if f == 0 {
			return c1 * (c0 ^ h)
		}
		if f != f {
			if user {
				return uintptr(maphashRand())
			}
			return uintptr(rand())
		}
		return maps.SimulationHash(p, h, 8)
	case abi.Complex64:
		return simulationTypeHash(abi.TypeFor[float32](), add(p, 4), simulationTypeHash(abi.TypeFor[float32](), p, h, user), user)
	case abi.Complex128:
		return simulationTypeHash(abi.TypeFor[float64](), add(p, 8), simulationTypeHash(abi.TypeFor[float64](), p, h, user), user)
	case abi.String:
		s := *(*string)(p)
		return maps.SimulationHash(unsafe.Pointer(unsafe.StringData(s)), h, uintptr(len(s)))
	case abi.Interface:
		var dynamic *_type
		var data *unsafe.Pointer
		if t.InterfaceType().NumMethod() == 0 {
			a := (*eface)(p)
			dynamic, data = a._type, &a.data
		} else {
			a := (*iface)(p)
			if a.tab == nil {
				return h
			}
			dynamic, data = a.tab.Type, &a.data
		}
		if dynamic == nil {
			return h
		}
		if dynamic.Equal == nil {
			panic(errorString("hash of unhashable type " + toRType(dynamic).string()))
		}
		q := *data
		if dynamic.IsDirectIface() {
			q = unsafe.Pointer(data)
		}
		return c1 * simulationTypeHash(dynamic, q, h^c0^uintptr(dynamic.Hash), user)
	case abi.Array:
		a := t.ArrayType()
		for i := range a.Len {
			h = simulationTypeHash(a.Elem, add(p, i*a.Elem.Size_), h, user)
		}
		return h
	case abi.Struct:
		for _, f := range t.StructType().Fields {
			if !f.Name.IsBlank() {
				h = simulationTypeHash(f.Typ, add(p, f.Offset), h, user)
			}
		}
		return h
	default:
		panic(errorString("hash of unhashable type " + toRType(t).string()))
	}
}

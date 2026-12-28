// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package maphash

import (
	"internal/abi"
	"internal/runtime/maps"
	"unsafe"
)

// Choose the hash function once. A seed used after a reset or on the
// other side of a bubble boundary must keep producing the same result.
type seedData struct {
	s          uint64
	simulation bool
}

func newSeed(s uint64) Seed { return Seed{s: s, simulation: maps.Replay()} }
func (seed Seed) hashBytes(buf []byte, state uint64) uint64 {
	if !seed.simulation {
		return rthash(buf, state)
	}
	if len(buf) == 0 {
		return state
	}
	return uint64(maps.SimulationHash(unsafe.Pointer(&buf[0]), uintptr(state), uintptr(len(buf))))
}

func (seed Seed) hashSimulationValue(t *abi.Type, p unsafe.Pointer) (uint64, bool) {
	if !seed.simulation {
		return 0, false
	}
	return uint64(maps.SimulationTypeHash(t, p, uintptr(seed.s), true)), true
}

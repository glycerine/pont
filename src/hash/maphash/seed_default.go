// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goexperiment.onethread

package maphash

import (
	"internal/abi"
	"unsafe"
)

type seedData struct{ s uint64 }

func newSeed(s uint64) Seed                            { return Seed{s: s} }
func (Seed) hashBytes(buf []byte, state uint64) uint64 { return rthash(buf, state) }

func (Seed) hashSimulationValue(*abi.Type, unsafe.Pointer) (uint64, bool) { return 0, false }

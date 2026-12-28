// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build !goexperiment.onethread

package maps

import "internal/abi"

type tableOrder struct{}

func newTableStorage(uint64) *table                                 { return new(table) }
func (*table) copyOrder(*table)                                     {}
func (*table) stamp(uint64) uint64                                  { return 0 }
func (*table) record(*abi.MapType, groupReference, uintptr, uint64) {}

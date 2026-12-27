// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goexperiment.onethread

package context

type childOrder = struct{}

func nextChildOrder() childOrder                         { return childOrder{} }
func orderedChildren(map[canceler]childOrder) []canceler { return nil }

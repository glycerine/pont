// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goexperiment.onethread || !synctest

package goexperiment

// BubbleReplay enables automatic replay for tagged, single-thread simulations.
const BubbleReplay = false

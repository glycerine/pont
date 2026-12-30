// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package bugs stores immutable, content-addressed Greenpack records in YogaDB.
//
//go:generate greenpack -file record.go -tests=false -io=false -gstring=false
package bugs

// Record is the on-disk and export schema. Never reuse a zid. Archive
// contains the exact versioned replay artifact, including all decisions.
type Record struct {
	Schema     uint64 `zid:"0"`
	Seed       uint64 `zid:"1"`
	Setup      string `zid:"2"`
	Executable string `zid:"3"`
	Signature  string `zid:"4"`
	Archive    []byte `zid:"5"`
	Parent     string `zid:"6"`
}

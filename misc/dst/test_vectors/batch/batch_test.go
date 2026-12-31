// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build pontfixture

package batch

import (
	"os"
	"testing"
	"time"
)

// Synchronize only the two harness parents, outside the simulations. This
// detects a coordinator that serializes Wait, even on a single-core host.
func TestMain(m *testing.M) {
	code := m.Run()
	if dir, name := os.Getenv("PONT_BATCH_BARRIER"), os.Getenv("PONT_TEST"); dir != "" && name != "" {
		if err := os.WriteFile(dir+"/"+name, nil, 0600); err != nil {
			panic(err)
		}
		for until := time.Now().Add(5 * time.Second); ; {
			files, err := os.ReadDir(dir)
			if err != nil {
				panic(err)
			}
			if len(files) >= 2 {
				break
			}
			if time.Now().After(until) {
				os.Exit(41)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if name := os.Getenv("PONT_BATCH_FAIL"); name != "" && name == os.Getenv("PONT_TEST") {
		os.Exit(42)
	}
	os.Exit(code)
}
func contest(t *testing.T) {
	ch := make(chan int, 2)
	go func() { ch <- 1 }()
	go func() { ch <- 2 }()
	if first := <-ch; first == 2 {
		t.Error("inverted")
	}
	<-ch
}
func TestA(t *testing.T) { contest(t) }
func TestB(t *testing.T) { contest(t) }

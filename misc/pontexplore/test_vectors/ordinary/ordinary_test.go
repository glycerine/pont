// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build pontfixture

// A fixture for the external runner. These tests have no explorer imports.
package ordinary

import (
	"os"
	"testing"
)

var visited bool

func TestFirst(t *testing.T) {
	if visited {
		t.Fatal("inherited state")
	}
	visited = true
	ch := make(chan int, 2)
	go func() { ch <- 1 }()
	go func() { ch <- 2 }()
	first := <-ch
	<-ch
	if first == 2 {
		t.Fatal("second sender ran first")
	}
}

func TestSecond(t *testing.T) {
	if visited {
		t.Fatal("inherited state")
	}
	visited = true
	t.Run("passing case", func(t *testing.T) { t.Parallel() })
	t.Run("broken", func(t *testing.T) { t.Cleanup(func() { t.Error("cleanup failed") }) })
}

func TestSkipped(t *testing.T) { t.Skip("not applicable") }
func TestLast(t *testing.T) {
	if os.Getenv("PONT_FIXTURE_SKIP") != "" {
		t.SkipNow()
	}
	if visited {
		t.Fatal("inherited state")
	}
}
func BenchmarkIgnored(b *testing.B) { b.Fatal("benchmark ran") }

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build linux && (amd64 || arm64) && !cgo && goexperiment.onethread

package tubeprobe

import (
	"runtime"
	"slices"
	"testing"
	"testing/explore"

	"github.com/glycerine/rpc25519/tube"
)

// Deliver an old-term append and a replacement in either order. A single
// receiver owns the log, as in an event loop. Replay the implementation
// against a plain slice oracle after each repair.
func TestTube(t *testing.T) {
	runtime.ResetDsimSeed(42)
	var log tube.TermsRLE
	for _, term := range []int64{1, 1, 2} {
		log.AddTerm(term)
	}
	c, err := explore.Freeze(func() {
		for round := range 3 {
			base := log.Endi
			term := int64(3 + round*2)
			in := make(chan int64, 2)
			go func() { in <- term }()
			go func() { in <- term + 1 }()
			first, second := <-in, <-in
			log.AddTerm(first)
			if second > first {
				log.Truncate(base, nil)
				log.AddTerm(second)
			}
			explore.Sometimes("replacement first", first > second)
			var expected tube.TermsRLE
			for _, v := range []int64{1, 1, 2, 4, 6, 8}[:4+round] {
				expected.AddTerm(v)
			}
			ok, common, snapshot := log.Extends(&expected)
			explore.Always("latest term survives", log.Equal(&expected) && ok && common == base+1 && !snapshot)
			var terms []int64
			for _, run := range log.Runs {
				for range run.Count {
					terms = append(terms, run.Term)
				}
			}
			explore.Always("plain log agrees", slices.Equal(terms, []int64{1, 1, 2, 4, 6, 8}[:4+round]))
			if first > second {
				// A late, superseded delivery triggers a snapshot check.
				expected.CompactNewBeg(3, nil)
				explore.Always("compact prefix", expected.BaseC == 2 && expected.CompactTerm == 1 && expected.Endi == base+1)
			}
			explore.Boundary()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	report, err := c.SearchTree(32, 3)
	if err != nil {
		t.Fatal(err)
	}
	union := map[uint64]bool{}
	minHits, maxHits := int(^uint(0)>>1), 0
	for i, r := range report.Trials {
		if r.Failed() {
			t.Fatalf("trial %d: %+v", i, r)
		}
		if err := c.Replay(r); err != nil {
			t.Fatalf("trial %d: %v", i, err)
		}
		for _, id := range r.Blocks {
			union[id] = true
		}
		minHits = min(minHits, len(r.Blocks))
		maxHits = max(maxHits, len(r.Blocks))
	}
	t.Logf("trials=%d promotions=%d resumes=%d hits=%d..%d union=%d", len(report.Trials), report.Promotions, report.Resumes, minHits, maxHits, len(union))
	if minHits == 0 || len(union) <= minHits {
		t.Fatal("expected distinct Tube counter sets with -covermode=atomic -coverpkg=github.com/glycerine/rpc25519/tube")
	}
}

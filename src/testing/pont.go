// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package testing

import (
	"fmt"
	"os"
	"slices"
	"time"
)

// The implementation lives in testdeps to avoid importing the explorer
// into testing. Non-Pont test drivers need not implement this interface.
type pontTestDeps interface {
	ExploreTest(string, func() (ok, skipped bool)) (bool, error)
}

// Only enumerate top-level tests, never examples, fuzz targets or benchmarks.
// Frame the list so TestMain output cannot accidentally become a test name.
func (m *M) pontList() bool {
	if os.Getenv("PONT_LIST_TESTS") != "1" {
		return false
	}
	if _, ok := m.deps.(pontTestDeps); !ok {
		return false
	}
	filter := newMatcher(m.deps.MatchString, *match, "-run", *skip)
	fmt.Println("PONT_TESTS_V1")
	for _, test := range m.tests {
		// Partial matches still need their parent to discover subtests.
		if _, ok, _ := filter.fullName(nil, test.Name); ok {
			fmt.Println(test.Name)
		}
	}
	fmt.Println("PONT_TESTS_END")
	// Outside the test list so older runners still parse the same names.
	fmt.Println("PONT_AUTO_POLICY_V1")
	fmt.Println("PONT_WORKERS_V1")
	fmt.Println("PONT_POOL_PROMOTION_V1")
	m.exitCode = 0
	return true
}

// Freeze before starting the alarm. The controller and runner enforce
// real deadlines, including for tests using a simulated clock.
func (m *M) pontTest() bool {
	name := os.Getenv("PONT_TEST")
	if name == "" || os.Getenv("PONT_CONTROL_DIR") == "" {
		return false
	}
	deps, ok := m.deps.(pontTestDeps)
	if !ok {
		return false
	}
	i := slices.IndexFunc(m.tests, func(test InternalTest) bool { return test.Name == name })
	if i < 0 {
		fmt.Fprintf(os.Stderr, "testing: no top-level test %q\n", name)
		m.exitCode = 2
		return true
	}
	// The same filter can match several top-level tests. Even if the
	// test supplies its own checkpoint, run just the selected parent.
	m.tests = m.tests[i : i+1]
	m.fuzzTargets, m.examples = nil, nil
	handled, err := deps.ExploreTest(name, func() (bool, bool) {
		var top *T
		tests := []InternalTest{{name, func(t *T) {
			top = t
			m.tests[0].F(t)
		}}}
		_, ok := runTests(m.deps.ModulePath(), m.deps.ImportPath(), m.deps.MatchString, tests, time.Time{})
		return ok, top != nil && top.Skipped()
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		m.exitCode = 1
		return true
	}
	if handled {
		m.exitCode = 0
	}
	return handled
}

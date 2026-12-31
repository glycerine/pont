// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

// Package unmarked has no dependency on the exploration SDK.
package unmarked

import "reflect"

// Every path has exactly the same number of choices. Only compiler
// coverage can reveal progress through the first two gates.
func crossed() bool {
	c := make(chan struct{})
	close(c)
	cases := make([]reflect.SelectCase, 32)
	for i := range cases {
		cases[i] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(c)}
	}
	stage := 0
	if first, _, _ := reflect.Select(cases); first == 17 {
		stage++
	}
	if second, _, _ := reflect.Select(cases); stage == 1 && second == 6 {
		stage++
	}
	third, _, _ := reflect.Select(cases)
	return stage == 2 && third == 21
}

// Each first choice executes a different block. All seven paths expose
// the same four continuations, so decision depth alone cannot help.
func independentPaths() int {
	c := make(chan struct{})
	close(c)
	cases := make([]reflect.SelectCase, 7)
	for i := range cases {
		cases[i] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(c)}
	}
	var value int
	switch first, _, _ := reflect.Select(cases); first {
	case 0:
		value = 0
	case 1:
		value = 4
	case 2:
		value = 8
	case 3:
		value = 12
	case 4:
		value = 16
	case 5:
		value = 20
	case 6:
		value = 24
	}
	last, _, _ := reflect.Select(cases[:4])
	return value + last
}

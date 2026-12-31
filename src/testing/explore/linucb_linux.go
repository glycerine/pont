// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"math"
	"math/bits"
)

// Disjoint LinUCB shares observations across parents, with separate
// regressions for squeezes, select overrides, timers and named faults. Only
// information available before trying the child may enter its features.
type contextual struct {
	models      [3]linearModel
	faults      map[uint64]*linearModel
	otherFaults linearModel
	names       [3]map[Event]uint16
}

func newContextual() *contextual {
	c := &contextual{faults: make(map[uint64]*linearModel)}
	for i := range c.models {
		c.models[i].init()
	}
	c.otherFaults.init()
	for i := range c.names {
		c.names[i] = make(map[Event]uint16)
	}
	return c
}

type trialContext struct {
	yields      uint64
	novel, hint bool
	names       uint16
	progress    bool
}

// Give the first four Cover names, Sometimes names and State pairs their
// own coordinates. Additional observations still contribute to reward.
// Assign slots in trace order, independent of map iteration or host timing.
func (c *contextual) context(r Result, novel, hint bool) trialContext {
	ctx := trialContext{yields: r.ComputeYields, novel: novel, hint: hint}
	// Bound memory even if a workload generates a different name per call.
	// Allocate in observation order, independent of candidate sampling.
	for _, d := range r.Choices {
		if len(c.faults) == 16 {
			break
		}
		if d.Kind == Fault && c.faults[d.Site] == nil {
			m := new(linearModel)
			m.init()
			c.faults[d.Site] = m
		}
	}
	for _, e := range r.Events {
		group := 0
		switch e.Kind {
		case "sometimes":
			group = 1
		case "cover":
		case "state":
			group = 2
		default:
			continue
		}
		names := c.names[group]
		mask := names[e]
		if mask == 0 && len(names) < 4 {
			mask = 1 << (4 * group)
			var used uint16
			for _, bit := range names {
				used |= bit
			}
			for used&mask != 0 {
				mask <<= 1
			}
			names[e] = mask
		}
		ctx.names |= mask
	}
	return ctx
}

type vector [21]float64

func (c *contextual) features(ctx trialContext, q campaignTrial, quantum uint32) (*linearModel, vector) {
	kind := 0 // squeeze
	if n := len(q.overrides); n != 0 {
		kind = q.overrides[n-1].Kind
	}
	x := vector{
		1,
		float64(bits.Len(uint(len(q.plan)+len(q.overrides)))) / 7,
		float64(bits.Len32(quantum)) / 32,
		q.position,
		float64(bits.Len(uint(q.width))) / 16,
		float64(bits.Len64(ctx.yields)) / 64,
	}
	if ctx.novel {
		x[6] = 1
	}
	if ctx.hint {
		x[7] = 1
	}
	for i := range 12 {
		x[8+i] = float64((ctx.names >> i) & 1)
	}
	if ctx.progress {
		x[20] = 1
	}
	if kind == Fault {
		if m := c.faults[q.faultSite]; m != nil {
			return m, x
		}
		return &c.otherFaults, x
	}
	return &c.models[kind], x
}

type linearModel struct {
	inverse [len(vector{})]vector
	weights vector
}

// Retain only the original features and model, never the worker trace.
type observation struct {
	model    *linearModel
	x        vector
	strategy string
	reward   float64
}

// A corrected target changes X'y but leaves X'X untouched. Apply the
// current inverse so later samples remain included exactly once.
func (o *observation) revise(delta float64) {
	for i, p := range o.model.project(o.x) {
		o.model.weights[i] += delta * p
	}
}

func (m *linearModel) init() {
	for i := range m.inverse {
		m.inverse[i][i] = 1 // unit ridge regularization
	}
}

func dot(x, y vector) float64 {
	sum := 0.0
	for i := range x {
		sum += x[i] * y[i]
	}
	return sum
}

func (m *linearModel) project(x vector) (v vector) {
	for i := range v {
		v[i] = dot(m.inverse[i], x)
	}
	return v
}

func (m *linearModel) score(x vector) float64 {
	return dot(m.weights, x) + math.Sqrt(max(0, dot(x, m.project(x))))
}

// Recursive least squares with a rank-one update of the inverse covariance.
// A training row needs no worker state.
func (m *linearModel) update(x vector, reward float64) {
	v := m.project(x)
	denom := 1 + dot(x, v)
	residual := reward - dot(m.weights, x)
	for i := range v {
		gain := v[i] / denom
		m.weights[i] += gain * residual
		for j := range v {
			m.inverse[i][j] -= gain * v[j]
		}
	}
}

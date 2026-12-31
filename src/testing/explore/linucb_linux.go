// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"math"
	"math/bits"
)

// Disjoint LinUCB shares observations across parents, with separate
// regressions for squeezes, select overrides and timer overrides. Only
// information available before trying the child may enter its features.
type contextual struct {
	models [3]linearModel
	names  [2]map[string]uint8
}

func newContextual() *contextual {
	c := &contextual{}
	for i := range c.models {
		for j := range c.models[i].inverse {
			c.models[i].inverse[j][j] = 1 // unit ridge regularization
		}
	}
	for i := range c.names {
		c.names[i] = make(map[string]uint8)
	}
	return c
}

type trialContext struct {
	yields      uint64
	novel, hint bool
	names       uint8
}

// Give the first four distinct Cover and four Sometimes names their own
// coordinates. Additional names still contribute to novelty and goal credit.
// Assign slots in trace order, independent of map iteration or host timing.
func (c *contextual) context(r Result, novel, hint bool) trialContext {
	ctx := trialContext{yields: r.ComputeYields, novel: novel, hint: hint}
	for _, e := range r.Events {
		group := 0
		switch e.Kind {
		case "sometimes":
			group = 1
		case "cover":
		default:
			continue
		}
		names := c.names[group]
		mask := names[e.Name]
		if mask == 0 && len(names) < 4 {
			mask = 1 << (4*group + len(names))
			names[e.Name] = mask
		}
		ctx.names |= mask
	}
	return ctx
}

type vector [16]float64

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
	for i := range 8 {
		x[8+i] = float64((ctx.names >> i) & 1)
	}
	return &c.models[kind], x
}

type linearModel struct {
	inverse [len(vector{})]vector
	weights vector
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
// No worker state or historical feature vectors are retained.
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

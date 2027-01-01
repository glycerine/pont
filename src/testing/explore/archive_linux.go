// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"internal/runtime/branch"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"
)

// Archive stores a root-relative result with the caller's simulation seed
// and setup identifier. Keep the matching executable and setup inputs.
// Only decode trusted local artifacts.
type Archive struct {
	Version                         int
	Executable, SetupHash, Settings string
	Seed                            uint64
	Setup                           string
	Test                            string `json:",omitempty"` // selected top-level Go test, if known
	Run                             string `json:",omitempty"` // subtest filter, if any
	Result                          Result
}

const archiveHeader = "PONT2\n"
const longHeader = "PONT3\n"
const archiveLimit = 16 << 20

// MarshalBinary compresses repeated candidate lists and observations.
func (a Archive) MarshalBinary() ([]byte, error) {
	if err := a.prepare(); err != nil {
		return nil, err
	}
	return a.compress(a.Result.large())
}

func (a *Archive) prepare() error {
	if a.Version == 0 {
		a.Version = 2
		var err error
		a.Executable, err = executable()
		if err != nil {
			return err
		}
		a.Settings = settings()
		a.SetupHash = a.digest()
	}
	return a.Validate(a.Seed, a.Setup)
}

// Keep the original format for short recordings. Switch before converting
// a potentially huge trace to decimal JSON. Include candidate widths.
func (r *Result) large() bool {
	n := len(r.Trace)
	for _, c := range r.Choices {
		n += branch.Header + len(c.Candidates)
	}
	return n > 1<<19
}

func (a Archive) compress(long bool) ([]byte, error) {
	header := archiveHeader
	var trace []uint64
	var choices []Choice
	if long {
		header = longHeader
		trace, choices = a.Result.Trace, a.Result.Choices
		a.Result.Trace, a.Result.Choices = trace[:0], choices[:0]
	}
	data, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if len(data) > archiveLimit {
		return nil, errors.New("explore: oversized archive")
	}
	var b bytes.Buffer
	b.WriteString(header)
	z := gzip.NewWriter(&b)
	if header == longHeader {
		if err := writeDecisions(z, trace, choices); err != nil {
			return nil, err
		}
	}
	if _, err := z.Write(data); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// UnmarshalBinary checks the format and compressed stream before replacing a.
func (a *Archive) UnmarshalBinary(b []byte) error {
	var decoded Archive
	if err := decoded.Inspect(b); err != nil {
		return err
	}
	if err := decoded.Validate(decoded.Seed, decoded.Setup); err != nil {
		return err
	}
	*a = decoded
	return nil
}

// Inspect decodes an artifact from another executable for offline indexing.
// It never authorizes replay. Validate against the workload before execution.
func (a *Archive) Inspect(b []byte) error {
	data, long := bytes.CutPrefix(b, []byte(longHeader))
	if !long {
		var ok bool
		data, ok = bytes.CutPrefix(b, []byte(archiveHeader))
		if !ok {
			return errors.New("explore: unknown archive version")
		}
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer z.Close()
	var trace []uint64
	var choices []Choice
	if long {
		trace, choices, err = readDecisions(z)
		if err != nil {
			return err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(z, archiveLimit+1))
	if err != nil {
		return err
	}
	if len(raw) > archiveLimit {
		return errors.New("explore: oversized archive")
	}
	var decoded Archive
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if long {
		if len(decoded.Result.Trace) != 0 || len(decoded.Result.Choices) != 0 {
			return errors.New("explore: duplicate archive decisions")
		}
		if len(trace) > 0 {
			decoded.Result.Trace = trace
		}
		if len(choices) > 0 {
			decoded.Result.Choices = choices
		}
	}
	if decoded.Version != 2 || decoded.Executable == "" || decoded.Setup == "" || decoded.digest() != decoded.SetupHash {
		return errors.New("explore: malformed archive metadata")
	}
	if _, err := encodeStream(decoded.Result, nil); err != nil {
		return err
	}
	*a = decoded
	return nil
}

// Hash the executable once in the controller. /proc/self/exe still
// refers to the mapped executable if its pathname has been replaced.
var executable = sync.OnceValues(func() (string, error) {
	f, err := os.Open("/proc/self/exe")
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
})

func settings() string { return runtimeSettings(true) }

func runtimeSettings(includeSeed bool) string {
	s := runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
	for _, key := range []string{"GODEBUG", "GOGC", "GOMEMLIMIT", "GO_DSIM_SEED", "GOMAXPROCS"} {
		if key == "GO_DSIM_SEED" && !includeSeed {
			continue
		}
		s += fmt.Sprintf(" %s=%q", key, os.Getenv(key))
	}
	return s
}
func (a Archive) digest() string {
	input := fmt.Sprintf("%d:%s", a.Seed, a.Setup)
	if a.Test != "" {
		input = fmt.Sprintf("test:%q:%s", a.Test, input)
	}
	if a.Run != "" {
		input = fmt.Sprintf("run:%q:%s", a.Run, input)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(input)))
}

// Validate checks the caller's actual seed and canonical setup inputs
// before running any simulation code. Include all workload parameters in setup.
func (a Archive) Validate(seed uint64, setup string) error {
	if a.Version != 2 {
		return errors.New("explore: unsupported stream version")
	}
	if setup == "" || a.Setup != setup || a.Seed != seed || a.SetupHash != a.digest() {
		return errors.New("explore: incompatible seed or setup")
	}
	if a.Settings != settings() {
		return errors.New("explore: runtime settings differ")
	}
	exe, err := executable()
	if err != nil {
		return err
	}
	if a.Executable != exe {
		return errors.New("explore: executable differs")
	}
	_, err = encodeStream(a.Result, nil)
	return err
}

// PONT3 carries counts, trace words and choice records in little-endian
// order inside the gzip stream, followed by the ordinary PONT2 metadata.
// Bound binary.Read/Write scratch space even for very long schedules.
func writeDecisions(w io.Writer, trace []uint64, choices []Choice) error {
	order := binary.LittleEndian
	if err := binary.Write(w, order, []uint64{uint64(len(trace)), uint64(len(choices))}); err != nil {
		return err
	}
	for part := range slices.Chunk(trace, 4096) {
		if err := binary.Write(w, order, part); err != nil {
			return err
		}
	}
	for _, c := range choices {
		h := []uint64{uint64(c.Kind), uint64(c.Position), c.Site, c.Actor, uint64(c.Pick), uint64(len(c.Candidates))}
		if err := binary.Write(w, order, h); err != nil {
			return err
		}
		for part := range slices.Chunk(c.Candidates, 4096) {
			if err := binary.Write(w, order, part); err != nil {
				return err
			}
		}
	}
	return nil
}

func readDecisions(r io.Reader) ([]uint64, []Choice, error) {
	order := binary.LittleEndian
	var h [branch.Header]uint64
	if err := binary.Read(r, order, h[:2]); err != nil {
		return nil, nil, err
	}
	if h[0] > branch.TraceWords || h[1] > branch.ChoiceWords/(branch.Header+2) {
		return nil, nil, errors.New("explore: oversized archive decisions")
	}
	trace := make([]uint64, int(h[0]))
	for part := range slices.Chunk(trace, 4096) {
		if err := binary.Read(r, order, part); err != nil {
			return nil, nil, err
		}
	}
	choices := make([]Choice, int(h[1]))
	left := uint64(branch.ChoiceWords)
	for i := range choices {
		if err := binary.Read(r, order, h[:]); err != nil {
			return nil, nil, err
		}
		if left < branch.Header || h[5] < 2 || h[5] > left-branch.Header {
			return nil, nil, errors.New("explore: invalid archive choice length")
		}
		left -= branch.Header + h[5]
		ids := make([]uint64, int(h[5]))
		for part := range slices.Chunk(ids, 4096) {
			if err := binary.Read(r, order, part); err != nil {
				return nil, nil, err
			}
		}
		choices[i] = Choice{int(h[0]), int(h[1]), h[2], h[3], int(h[4]), ids}
	}
	return trace, choices, nil
}

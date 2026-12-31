// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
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
const archiveLimit = 16 << 20

// MarshalBinary compresses repeated candidate lists and observations.
func (a Archive) MarshalBinary() ([]byte, error) {
	if err := a.prepare(); err != nil {
		return nil, err
	}
	return a.compress()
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

func (a Archive) compress() ([]byte, error) {
	data, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if len(data) > archiveLimit {
		return nil, errors.New("explore: oversized archive")
	}
	var b bytes.Buffer
	b.WriteString(archiveHeader)
	z := gzip.NewWriter(&b)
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
	data, ok := bytes.CutPrefix(b, []byte(archiveHeader))
	if !ok {
		return errors.New("explore: unknown archive version")
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer z.Close()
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

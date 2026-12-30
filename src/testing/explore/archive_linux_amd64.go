// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package explore

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
)

// Archive stores a root-relative result with the caller's simulation seed
// and setup identifier. Keep the matching executable and setup inputs.
// Only decode trusted local artifacts.
type Archive struct {
	Seed   uint64
	Setup  string
	Result Result
}

const archiveHeader = "PONT1\n"
const archiveLimit = 16 << 20

// MarshalBinary compresses repeated candidate lists and observations.
func (a Archive) MarshalBinary() ([]byte, error) {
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
	*a = decoded
	return nil
}

// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
)

const (
	chunkSize   = 32 << 10
	spoolHeader = "PONT-SPOOL1\n"
	chunkFile   = "trace.chunks"
)

type traceSpool struct {
	dir             string
	index           map[[32]byte]chunkRef
	written, reused int
}

type chunkRef struct {
	Offset int64
	Size   int
}

type manifest struct {
	Digest [32]byte
	Chunks []chunkRef
}

// Put the trace before any branch-specific metadata so even different
// interventions share their common prefix. Hits are already sparse and
// ordered. Store the gap to the preceding block, preserving the original.
type spoolEntry struct {
	Trace   []uint64
	Choices []Choice
	Meta    Archive
}

func (s *traceSpool) append(a Archive) ([]byte, error) {
	// Small findings need no extra file or second compression pass.
	if a.Result.large() || len(a.Result.Trace)+len(a.Result.Choices)*8+len(a.Result.Blocks) < 512 {
		return a.MarshalBinary()
	}
	if err := a.prepare(); err != nil {
		return nil, err
	}
	entry := spoolEntry{a.Result.Trace, a.Result.Choices, a}
	r := &entry.Meta.Result
	r.Trace, r.Choices = nil, nil
	r.Blocks = slices.Clone(r.Blocks)
	for i := len(r.Blocks) - 1; i > 0; i-- {
		r.Blocks[i] -= r.Blocks[i-1]
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	// Leave room for the extra framing and for restoring absolute IDs.
	if len(raw)+len(r.Blocks)*20+1024 > archiveLimit {
		return a.compress(false)
	}
	if s.index == nil {
		s.index = make(map[[32]byte]chunkRef)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, chunkFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	m := manifest{Digest: sha256.Sum256(raw)}
	err = s.writeChunks(f, raw, &m)
	// The caller publishes the reference with a rename only after every
	// chunk has been written and closed. A killed writer can leave a tail.
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	b, err := json.Marshal(m)
	return append([]byte(spoolHeader), b...), err
}

func (s *traceSpool) writeChunks(f *os.File, raw []byte, m *manifest) error {
	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	for part := range slices.Chunk(raw, chunkSize) {
		key := sha256.Sum256(part)
		ref, ok := s.index[key]
		if ok {
			s.reused++
		} else {
			buf.Reset()
			z.Reset(&buf)
			if _, err := z.Write(part); err != nil {
				return err
			}
			if err := z.Close(); err != nil {
				return err
			}
			ref = chunkRef{offset, buf.Len()}
			if _, err := f.Write(buf.Bytes()); err != nil {
				return err
			}
			offset += int64(ref.Size)
			s.written++
			if len(s.index) < 65536 {
				s.index[key] = ref
			}
		}
		m.Chunks = append(m.Chunks, ref)
	}
	return nil
}

// ReadFinding reads a trusted standalone archive or expands a completed
// campaign reference next to its append-only trace file. The returned
// archive is self-contained. Inspection and replay still validate it.
func ReadFinding(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	body, ok := bytes.CutPrefix(b, []byte(spoolHeader))
	if !ok {
		return b, nil
	}
	bad := errors.New("explore: invalid or incomplete finding spool")
	var m manifest
	if len(body) > 64<<10 || json.Unmarshal(body, &m) != nil || len(m.Chunks) > archiveLimit/chunkSize {
		return nil, bad
	}
	f, err := os.Open(filepath.Join(filepath.Dir(path), chunkFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var raw bytes.Buffer
	for _, ref := range m.Chunks {
		if ref.Offset < 0 || ref.Size <= 0 || ref.Size > chunkSize+1024 {
			return nil, bad
		}
		z, err := gzip.NewReader(io.NewSectionReader(f, ref.Offset, int64(ref.Size)))
		if err != nil {
			return nil, bad
		}
		n, err := io.Copy(&raw, io.LimitReader(z, chunkSize+1))
		if errors.Join(err, z.Close()) != nil || n > chunkSize {
			return nil, bad
		}
	}
	var entry spoolEntry
	if sha256.Sum256(raw.Bytes()) != m.Digest || json.Unmarshal(raw.Bytes(), &entry) != nil {
		return nil, bad
	}
	r := &entry.Meta.Result
	r.Trace, r.Choices = entry.Trace, entry.Choices
	for i := 1; i < len(r.Blocks); i++ {
		r.Blocks[i] += r.Blocks[i-1]
	}
	// PONT-SPOOL1 always reconstructs the original PONT2 bytes.
	return entry.Meta.compress(false)
}

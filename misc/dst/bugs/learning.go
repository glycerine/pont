// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package bugs

import (
	"bytes"
	"crypto/sha256"
	"errors"
)

// Learning is a replaceable controller cache. Only findings use the
// content-addressed Greenpack namespace and appear in IDs.
const learningPrefix = "pont/learning/1/"
const learningLimit = 64 << 10

func (s *Store) Learning(scope string) ([]byte, error) {
	b, found, _, _, err := s.s.Get(learningPrefix + idOf([]byte(scope)))
	if err != nil || !found {
		return nil, err
	}
	if len(b) <= sha256.Size || len(b) > learningLimit+sha256.Size {
		return nil, errors.New("bugs: invalid learning record length")
	}
	data := b[sha256.Size:]
	sum := sha256.Sum256(data)
	if !bytes.Equal(sum[:], b[:sha256.Size]) {
		return nil, errors.New("bugs: corrupt learning record")
	}
	return bytes.Clone(data), nil
}

func (s *Store) SaveLearning(scope string, data []byte) error {
	if len(data) == 0 || len(data) > learningLimit {
		return errors.New("bugs: invalid learning record length")
	}
	sum := sha256.Sum256(data)
	if _, err := s.s.Put(learningPrefix+idOf([]byte(scope)), append(sum[:], data...), 1); err != nil {
		return err
	}
	return s.s.Sync()
}

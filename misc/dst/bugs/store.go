// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package bugs

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing/explore"

	"github.com/glycerine/yogadb"
)

const prefix = "pont/bug/1/"

// Store belongs to one controller goroutine. Do not open it in a worker.
type Store struct {
	db *yogadb.FlexDB
	s  *yogadb.SessionPerGoro
}

func Open(path string) (*Store, error) {
	db, err := yogadb.OpenFlexDB(path, &yogadb.Config{CacheMB: 8})
	if err != nil {
		return nil, err
	}
	db.AllowReads()
	return &Store{db, db.NewSessionPerGoro()}, nil
}

// WithReader gives the calling goroutine its own YogaDB session while a
// campaign owns the database. The caller must finish before Store.Close.
func (s *Store) WithReader(read func(*Store) error) (err error) {
	session := s.db.NewSessionPerGoro()
	defer func() { err = errors.Join(err, session.Close()) }()
	return read(&Store{db: s.db, s: session})
}

func (s *Store) Close() error {
	err := s.s.Close()
	s.db.Close()
	return err
}

func idOf(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Save retains the exact archive, including compressed bytes. Equal
// records deduplicate. A reduced finding links to its unchanged original.
func (s *Store) Save(data []byte, parent string) (string, error) {
	var a explore.Archive
	if err := a.Inspect(data); err != nil {
		return "", err
	}
	if !a.Result.Failed() {
		return "", errors.New("bugs: no failure to save")
	}
	if parent != "" {
		if _, err := s.Get(parent); err != nil {
			return "", err
		}
	}
	r := Record{Schema: 1, Seed: a.Seed, Setup: a.Setup, Executable: a.Executable, Signature: a.Result.Signature(), Archive: data, Parent: parent}
	buf, err := r.MarshalMsg(nil)
	if err != nil {
		return "", err
	}
	id := idOf(buf)
	key := prefix + id
	old, found, _, _, err := s.s.Get(key)
	if err != nil {
		return "", err
	}
	if found && !bytes.Equal(old, buf) {
		return "", errors.New("bugs: existing record failed integrity check")
	}
	if !found {
		if _, err = s.s.Put(key, buf, 1); err != nil {
			return "", err
		}
	}
	if err = s.s.Sync(); err != nil {
		return "", err
	}
	return id, nil
}

// Binary returns the original Greenpack bytes, without re-encoding.
func (s *Store) Binary(id string) ([]byte, error) {
	if len(id) != 64 {
		return nil, os.ErrNotExist
	}
	b, found, _, _, err := s.s.Get(prefix + id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, os.ErrNotExist
	}
	if idOf(b) != id {
		return nil, errors.New("bugs: corrupt Greenpack record")
	}
	return bytes.Clone(b), nil
}

func (s *Store) Get(id string) (Record, error) {
	var r Record
	b, err := s.Binary(id)
	if err != nil {
		return r, err
	}
	err = r.decode(b)
	return r, err
}

func (r *Record) decode(b []byte) error {
	tail, err := r.UnmarshalMsg(b)
	if err != nil {
		return err
	}
	if len(tail) != 0 || r.Schema != 1 {
		return errors.New("bugs: invalid Greenpack schema")
	}
	return nil
}

// WalkMetadata visits verified records in ID order without expanding replay
// traces. The visitor receives a copy with Archive omitted. Reuse one archive
// buffer even when the corpus contains thousands of large findings.
func (s *Store) WalkMetadata(visit func(id string, r Record)) error {
	return s.s.View(func(tx *yogadb.ReadOnlyTx) error {
		it := tx.NewIter()
		defer it.Close()
		var scratch []byte
		for it.Seek(prefix); it.Valid() && strings.HasPrefix(it.Key(), prefix); it.Next() {
			id := strings.Clone(it.Key()[len(prefix):])
			data, _, _, err := it.FetchV()
			if err != nil {
				return fmt.Errorf("bugs: read %s: %w", id, err)
			}
			if idOf(data) != id {
				return fmt.Errorf("bugs: corrupt Greenpack record %s", id)
			}
			r := Record{Archive: scratch}
			if err := r.decode(data); err != nil {
				return fmt.Errorf("bugs: decode %s: %w", id, err)
			}
			scratch, r.Archive = r.Archive[:0], nil
			visit(id, r)
		}
		return nil
	})
}

func (s *Store) IDs() ([]string, error) {
	ids := []string{}
	err := s.s.View(func(tx *yogadb.ReadOnlyTx) error {
		it := tx.NewIter()
		defer it.Close()
		for it.Seek(prefix); it.Valid() && strings.HasPrefix(it.Key(), prefix); it.Next() {
			ids = append(ids, strings.Clone(it.Key()[len(prefix):]))
		}
		return nil
	})
	return ids, err
}

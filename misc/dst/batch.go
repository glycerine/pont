// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

// A batch resumes at test boundaries. Use the saved result as a write-ahead
// record for the only mutable side effect, replacing a training cache. The
// immutable findings have already been synced by Store.Save.
type batchJournal struct {
	dir      *os.File
	identity [32]byte
	pass     uint64
}

type batchSpec struct {
	Continuous                                          bool `json:",omitempty"`
	Version                                             int
	Runner, Binary                                      [32]byte
	Database, Pattern, Policy, Quanta, Rotation, Inputs string
	Tests                                               []string
	Seed                                                uint64
	Workers, Trials, Fanout, Quantum, MaxSqueeze        int
	Timeout, Wall                                       time.Duration
	CheckpointKiB                                       int64
	AutoCheckpoints                                     bool `json:",omitempty"`
	Fresh                                               bool
	Runtime                                             map[string]string
}

type completedTest struct {
	Pass     uint64
	Batch    [32]byte
	Result   testResult
	Scope    string
	Previous [32]byte
	Update   []byte
}

// Changing -jobs or affinity on resume must not change the worker width
// that selected the plans. openBatch verifies the full manifest under
// the directory lock before using any results or learning.
func (o *campaignOptions) resumeWidth() error {
	data, err := os.ReadFile(filepath.Join(o.resume, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var spec batchSpec
	if json.Unmarshal(data, &spec) != nil || spec.Workers < 1 || spec.Workers > explore.MaxWorkers {
		return errors.New("invalid worker count in resume manifest")
	}
	if o.jobs*spec.Workers > 256 {
		return fmt.Errorf("resume uses %d workers per test, reduce -jobs to %d or less", spec.Workers, 256/spec.Workers)
	}
	o.workers = spec.Workers
	return nil
}

func fileDigest(path string) ([32]byte, error) {
	var sum [32]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return sum, err
	}
	h.Sum(sum[:0])
	return sum, nil
}

func (o campaignOptions) openBatch(binary, pattern string, seed uint64, budget int, timeout time.Duration, names []string) (*batchJournal, error) {
	spec := batchSpec{Version: 1, Continuous: o.continuous, Pattern: pattern, Policy: o.policy, Quanta: o.quanta, Rotation: o.rotation,
		Tests: names, Seed: seed, Workers: o.workers, Trials: budget, Fanout: o.fanout, Quantum: o.quantum, MaxSqueeze: o.maxSqueeze,
		Timeout: timeout, Wall: o.wall, CheckpointKiB: o.checkpointKiB, AutoCheckpoints: o.autoCheckpoints, Fresh: o.fresh, Inputs: o.inputs,
		Runtime: map[string]string{}}
	for _, k := range []string{"GOGC", "GODEBUG", "GOMEMLIMIT", "GOMAXPROCS"} {
		spec.Runtime[k] = os.Getenv(k)
	}
	var err error
	if spec.Runner, err = fileDigest("/proc/self/exe"); err != nil {
		return nil, err
	}
	if spec.Binary, err = fileDigest(binary); err != nil {
		return nil, err
	}
	if o.build != "" && o.build != fmt.Sprintf("%x", spec.Binary) {
		return nil, errors.New("workload changed during discovery")
	}
	db, err := filepath.Abs(o.dbPath)
	if err != nil {
		return nil, err
	}
	if spec.Database, err = filepath.EvalSymlinks(db); err != nil {
		return nil, err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(o.resume, 0700); err != nil {
		return nil, err
	}
	dir, err := os.Open(o.resume)
	if err != nil {
		return nil, err
	}
	j := &batchJournal{dir: dir, identity: sha256.Sum256(data)}
	err = j.init(data)
	if err == nil && spec.Continuous {
		err = j.readPass()
	}
	if err != nil {
		j.close()
		return nil, fmt.Errorf("resume %s: %w", o.resume, err)
	}
	return j, nil
}

// Reuse the same per-test files across passes. The cursor advances only
// after all results are committed and the report has been published.
func (j *batchJournal) readPass() error {
	b, err := os.ReadFile(filepath.Join(j.dir.Name(), "pass"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) != 8+sha256.Size || sha256.Sum256(b[:8]) != [sha256.Size]byte(b[8:]) {
		return errors.New("invalid campaign pass number")
	}
	j.pass = binary.LittleEndian.Uint64(b)
	return nil
}

func (j *batchJournal) advance() error {
	b := binary.LittleEndian.AppendUint64(nil, j.pass+1)
	sum := sha256.Sum256(b)
	if err := j.publish(filepath.Join(j.dir.Name(), "pass"), append(b, sum[:]...)); err != nil {
		return err
	}
	j.pass++
	return nil
}

func (j *batchJournal) init(data []byte) error {
	if err := syscall.Flock(int(j.dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	path := filepath.Join(j.dir.Name(), "manifest.json")
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		files, err := j.dir.Readdirnames(-1)
		if err != nil {
			return err
		}
		for _, name := range files {
			if !strings.HasPrefix(name, ".dst-") {
				return errors.New("expected an empty directory or existing batch")
			}
		}
		return j.publish(path, data)
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(old, data) {
		return errors.New("batch manifest mismatch (runner, workload, database, inputs or campaign settings changed); use -resume DIR with a new directory for a different campaign")
	}
	return nil
}

func (j *batchJournal) close() { j.dir.Close() }

func (j *batchJournal) publish(path string, data []byte) error {
	if err := atomicOutput(path, data, true); err != nil {
		return err
	}
	return j.dir.Sync()
}

func (j *batchJournal) path(test string) string {
	return filepath.Join(j.dir.Name(), fmt.Sprintf("%x", sha256.Sum256([]byte(test))))
}

func (j *batchJournal) commit(s *bugs.Store, r testResult, scope string, update []byte) error {
	if j == nil {
		if update != nil {
			return s.SaveLearning(scope, update)
		}
		return nil
	}
	row := completedTest{Batch: j.identity, Pass: j.pass, Result: r, Scope: scope, Update: update}
	if update != nil {
		prior, err := s.Learning(scope)
		if err != nil {
			return err
		}
		row.Previous = sha256.Sum256(prior)
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	if err = j.publish(j.path(r.Test)+".pending", append(sum[:], data...)); err != nil {
		return err
	}
	return j.finish(s, row)
}

// A crash can leave a synced training update with the pending name still
// visible. Never refit twice or overwrite a different subsequent campaign.
func (j *batchJournal) finish(s *bugs.Store, row completedTest) error {
	if row.Update != nil {
		current, err := s.Learning(row.Scope)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, row.Update) {
			if row.Previous != sha256.Sum256(current) {
				return errors.New("training changed during recovery")
			}
			if err = s.SaveLearning(row.Scope, row.Update); err != nil {
				return err
			}
		}
	}
	path := j.path(row.Result.Test)
	if err := os.Rename(path+".pending", path+".done"); err != nil {
		return err
	}
	return j.dir.Sync()
}

func (j *batchJournal) restore(s *bugs.Store, r *testResult) (bool, error) {
	if j == nil {
		return false, nil
	}
	path := j.path(r.Test)
	// A pending update for this pass can coexist with the preceding
	// pass's completed record. Finish the update first.
	raw, err := os.ReadFile(path + ".pending")
	pending := err == nil
	if errors.Is(err, os.ErrNotExist) {
		raw, err = os.ReadFile(path + ".done")
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	var row completedTest
	if len(raw) <= sha256.Size || sha256.Sum256(raw[sha256.Size:]) != [sha256.Size]byte(raw) ||
		json.Unmarshal(raw[sha256.Size:], &row) != nil || row.Batch != j.identity ||
		row.Pass > j.pass || pending && row.Pass != j.pass ||
		row.Result.Test != r.Test || row.Result.Error != "" || len(row.Result.Stats) == 0 {
		return false, fmt.Errorf("invalid batch record for %s", r.Test)
	}
	if row.Pass != j.pass {
		return false, nil
	}
	for _, id := range row.Result.IDs {
		if _, err = s.Get(id); err != nil {
			return false, fmt.Errorf("batch finding %s: %w", id, err)
		}
	}
	if pending {
		if err = j.finish(s, row); err != nil {
			return false, err
		}
	}
	*r = row.Result
	return true, nil
}

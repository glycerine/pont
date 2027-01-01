// Copyright 2027 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/explore"

	"github.com/glycerine/pont/dst/bugs"
	rpc "github.com/glycerine/rpc_hybrid"
)

func TestLiveFindingQuery(t *testing.T) {
	// Exercise the fallback port even on machines already running dst.
	l, err := net.Listen("tcp4", "127.0.0.1:5252")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("loopback unavailable: %v", err)
	}
	if err == nil {
		defer l.Close()
	} else if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatal(err)
	}
	db := t.TempDir()
	s, err := bugs.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stop, err := serveQueries(db, s)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	path := filepath.Join(db, queryFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var endpoint queryEndpoint
	if err = json.Unmarshal(data, &endpoint); err != nil || endpoint.Addr == "127.0.0.1:5252" {
		t.Fatal("expected a fallback endpoint", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("endpoint permissions", err)
	}
	var out bytes.Buffer
	check := func(args []string, ids bool) {
		t.Helper()
		out.Reset()
		var want bytes.Buffer
		if err := findingQuery(&want, s, args, ids); err != nil {
			t.Fatal(err)
		}
		if err := requestFindings(&out, endpoint, args, ids); err != nil || !bytes.Equal(out.Bytes(), want.Bytes()) {
			t.Fatalf("live %v: got %d bytes, want %d bytes, error %v", args, out.Len(), want.Len(), err)
		}
	}
	check([]string{"list"}, false)
	a := explore.Archive{Setup: "live", Result: explore.Result{Status: 512, PanicSite: 1234}}
	artifact, err := a.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Save(artifact, "")
	if err != nil {
		t.Fatal(err)
	}
	check([]string{"list"}, false)
	check([]string{"list"}, true)
	check([]string{"list", id}, false)
	check([]string{"inspect", id}, false)
	for _, args := range [][]string{nil, {"save", "forbidden"}, {"inspect", strings.Repeat("0", 64)}} {
		if err := requestFindings(&out, endpoint, args, false); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	// Exercise a reply spanning multiple download messages.
	a.Setup = strings.Repeat("x", rpc.UserMaxPayload+1)
	artifact, err = a.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	id, err = s.Save(artifact, "")
	if err != nil {
		t.Fatal(err)
	}
	check([]string{"inspect", id}, false)
	endpoint.Token = "wrong"
	if err := requestFindings(&out, endpoint, []string{"list"}, false); err == nil {
		t.Fatal("accepted another campaign's credential")
	}
}

// Copyright 2027 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/glycerine/pont/dst/bugs"
	rpc "github.com/glycerine/rpc_hybrid"
)

const queryFile = ".dst-query.json"

type queryEndpoint struct {
	Addr, Token string
	PID         int
}
type queryRequest struct {
	Args  []string
	IDs   bool
	Token string
}

func queryConfig() *rpc.Config {
	cfg := rpc.NewConfig()
	cfg.TCPonly_no_TLS = true
	cfg.HTTPConnectRequired = true
	cfg.QuietTestMode = true
	cfg.ServerAutoCreateClientsToDialOtherServers = false
	cfg.ConnectTimeout = 2 * time.Second
	return cfg
}

// Own the listener so a port collision is handled before entering rpc_hybrid.
func serveQueries(db string, store *bugs.Store) (func(), error) {
	l, err := net.Listen("tcp4", "127.0.0.1:5252")
	if errors.Is(err, syscall.EADDRINUSE) {
		l, err = net.Listen("tcp4", "127.0.0.1:0")
	}
	if err != nil {
		return nil, err
	}
	ep := queryEndpoint{Addr: l.Addr().String(), Token: rand.Text(), PID: os.Getpid()}
	path := filepath.Join(db, queryFile)
	raw, err := json.Marshal(ep)
	if err != nil {
		l.Close()
		return nil, err
	}
	srv := rpc.NewServer("dst", queryConfig())
	var mu sync.RWMutex // exclude database close from active reader sessions
	srv.RegisterServerSendsDownloadFunc("dst.query.v1", func(_ *rpc.Server, ctx context.Context, in *rpc.Message, send func(context.Context, *rpc.Message, bool) error, last *rpc.Message) error {
		var q queryRequest
		if err := json.Unmarshal([]byte(in.HDR.Args["downloadRequestedPath"]), &q); err != nil || q.Token != ep.Token {
			return errors.New("invalid query credentials")
		}
		var buf bytes.Buffer
		err := func() error {
			mu.RLock()
			defer mu.RUnlock()
			if store == nil {
				return errors.New("campaign has stopped")
			}
			return store.WithReader(func(reader *bugs.Store) error { return findingQuery(&buf, reader, q.Args, q.IDs) })
		}()
		// A normal final reply also carries application errors.
		if err != nil {
			last.JobErrs = err.Error()
			return nil
		}
		for buf.Len() > 0 {
			part := rpc.NewMessageFromBytes(buf.Next(min(buf.Len(), rpc.UserMaxPayload)))
			if err := send(ctx, part, buf.Len() == 0); err != nil {
				return err
			}
		}
		return nil
	})
	mux := http.NewServeMux()
	mux.Handle(rpc.DefaultRPCPath, srv)
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := writeOutput(path, raw); err != nil {
		l.Close()
		return nil, err
	}
	go httpServer.Serve(l)
	return func() {
		os.Remove(path)
		httpServer.Close()
		srv.GetHostHalter().RequestStop()
		mu.Lock()
		store = nil
		mu.Unlock()
	}, nil
}

func remoteQuery(w io.Writer, db string, args []string, ids bool) error {
	raw, err := os.ReadFile(filepath.Join(db, queryFile))
	if err != nil {
		return fmt.Errorf("cannot read campaign endpoint: %w", err)
	}
	var ep queryEndpoint
	if err := json.Unmarshal(raw, &ep); err != nil {
		return err
	}
	// Only called after another process has locked the corpus. A crash can
	// leave an endpoint file whose port now belongs to something else.
	lock, err := os.Open(filepath.Join(db, "FLEXDB.LOCK"))
	if err != nil {
		return err
	}
	defer lock.Close()
	fl := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(lock.Fd(), syscall.F_GETLK, &fl); err != nil {
		return err
	}
	if fl.Type != syscall.F_WRLCK || ep.PID <= 0 || int(fl.Pid) != ep.PID {
		return errors.New("published campaign endpoint does not belong to the current YogaDB lock holder")
	}
	return requestFindings(w, ep, args, ids)
}

func requestFindings(w io.Writer, ep queryEndpoint, args []string, ids bool) error {
	addr, err := netip.ParseAddrPort(ep.Addr)
	if err != nil || !addr.Addr().IsLoopback() || ep.Token == "" {
		return errors.New("invalid local campaign endpoint")
	}
	cfg := queryConfig()
	cfg.ClientDialToHostPort = ep.Addr
	client, err := rpc.NewClient("dst-query", cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := client.StartWithCtx(ctx); err != nil {
		return err
	}
	defer client.Close()
	body, err := json.Marshal(queryRequest{args, ids, ep.Token})
	if err != nil {
		return err
	}
	d, err := client.RequestDownload(ctx, "dst.query.v1", string(body))
	if err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-client.GetHostHalter().ReqStop.Chan:
			return errors.New("campaign query connection closed")
		case m := <-d.ErrorCh:
			if m == nil {
				return io.ErrUnexpectedEOF
			}
			return fmt.Errorf("campaign query failed: %s", m.JobErrs)
		case m := <-d.ReadDownloadsCh:
			if m == nil {
				return io.ErrUnexpectedEOF
			}
			if m.JobErrs != "" {
				return errors.New(m.JobErrs)
			}
			if m.HDR.Typ == rpc.CallRPCReply {
				return nil
			}
			if _, err := w.Write(m.JobSerz); err != nil {
				return err
			}
		}
	}
}

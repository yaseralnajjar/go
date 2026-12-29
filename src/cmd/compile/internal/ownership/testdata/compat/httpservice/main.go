// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command httpservice serves a shared counter on an ephemeral loopback
// port. It prints the listening address and drains requests on stdin EOF.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

type counter struct {
	mu      sync.Mutex
	value   int64
	waiting int
	changed chan struct{}
}

type snapshot struct {
	Value   int64 `json:"value"`
	Waiting int   `json:"waiting"`
}

func (c *counter) state() snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return snapshot{c.value, c.waiting}
}

func respond(w http.ResponseWriter, state snapshot) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(state); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
}

func (c *counter) add(w http.ResponseWriter, r *http.Request) {
	var update struct {
		Delta int64 `json:"delta"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(&update) != nil || d.Decode(new(any)) != io.EOF || update.Delta <= 0 {
		http.Error(w, "expected one positive delta", http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	if c.value > 1<<63-1-update.Delta {
		c.mu.Unlock()
		http.Error(w, "counter overflow", http.StatusConflict)
		return
	}
	c.value += update.Delta
	state := snapshot{c.value, c.waiting}
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
	respond(w, state)
}

// A reader waiting for a change takes the value and notification channel
// under the same lock, so a concurrent update cannot be missed.
func (c *counter) get(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if !q.Has("since") {
		respond(w, c.state())
		return
	}
	since, err := strconv.ParseInt(q.Get("since"), 10, 64)
	wait, e := time.ParseDuration(q.Get("wait"))
	if err != nil || since < 0 || e != nil || wait <= 0 || wait > 30*time.Second {
		http.Error(w, "invalid since or wait", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	c.mu.Lock()
	if c.value != since {
		state := snapshot{c.value, c.waiting}
		c.mu.Unlock()
		respond(w, state)
		return
	}
	changed := c.changed
	c.waiting++
	c.mu.Unlock()
	select {
	case <-changed:
	case <-ctx.Done():
	}
	c.mu.Lock()
	c.waiting--
	state := snapshot{c.value, c.waiting}
	c.mu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	if state.Value == since {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	respond(w, state)
}

func serve() error {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	c := &counter{changed: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /counter", c.add)
	mux.HandleFunc("GET /counter", c.get)
	s := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second}
	stopped := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, os.Stdin)
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		if shutdownErr := s.Shutdown(ctx); shutdownErr != nil {
			err = shutdownErr
		}
		stopped <- err
	}()
	fmt.Println(ln.Addr())
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

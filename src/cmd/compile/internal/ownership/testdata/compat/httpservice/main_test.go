// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var service = flag.String("service", "", "path to the server executable (default: build with go on PATH)")

type result struct {
	Value   int64 `json:"value"`
	Waiting int   `json:"waiting"`
}

type client struct {
	base string
	http *http.Client
}

func (c client) call(ctx context.Context, query, body string, status int) (result, error) {
	var state result
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+query, strings.NewReader(body))
	if err != nil {
		return state, err
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return state, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return state, err
	}
	if resp.StatusCode != status {
		return state, fmt.Errorf("%s %s returned %s, want %d: %q", method, query, resp.Status, status, data)
	}
	if status == http.StatusOK {
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			return state, fmt.Errorf("unexpected content type %q", ct)
		}
		err = json.Unmarshal(data, &state)
	}
	return state, err
}

func (c client) waitFor(t *testing.T, want result) {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for {
		s, err := c.call(t.Context(), "", "", 200)
		if err != nil {
			t.Fatal(err)
		}
		if s == want {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("state %+v, want %+v", s, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestService(t *testing.T) {
	path := *service
	if path == "" {
		path = filepath.Join(t.TempDir(), "service")
		if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", path, ".").CombinedOutput(); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
	}
	t.Logf("server %s", path)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	addr, err := netip.ParseAddrPort(strings.TrimSpace(line))
	if err != nil || !addr.Addr().IsLoopback() {
		t.Fatalf("invalid server address %q", line)
	}
	c := client{"http://" + addr.String() + "/counter", &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}}
	defer c.http.CloseIdleConnections()
	for _, body := range []string{"{", `{"delta":0}`, `{"delta":1,"extra":true}`, `{"delta":1} {}`, strings.Repeat(" ", 4096) + `{"delta":1}`} {
		if _, err := c.call(ctx, "", body, 400); err != nil {
			t.Fatal(err)
		}
	}
	c.waitFor(t, result{})
	begin := time.Now()
	if _, err := c.call(ctx, "?since=0&wait=40ms", "", 204); err != nil {
		t.Fatal(err)
	}
	if time.Since(begin) < 40*time.Millisecond {
		t.Fatal("long poll returned before deadline")
	}

	// Observe registration before cancellation, then wait for the server
	// to release its waiter before publishing any changes.
	type reply struct {
		state result
		err   error
	}
	poll := func(ctx context.Context) <-chan reply {
		done := make(chan reply, 1)
		go func() {
			s, e := c.call(ctx, "?since=0&wait=20s", "", 200)
			done <- reply{s, e}
		}()
		return done
	}
	sub, stop := context.WithCancel(ctx)
	defer stop()
	cancelled := poll(sub)
	c.waitFor(t, result{Waiting: 1})
	stop()
	if r := <-cancelled; !errors.Is(r.err, context.Canceled) {
		t.Fatalf("cancel: %+v", r)
	}
	c.waitFor(t, result{})

	woken := poll(ctx)
	c.waitFor(t, result{Waiting: 1})
	const count = 64
	updates := make(chan reply, count)
	for range count {
		go func() {
			s, e := c.call(ctx, "", `{"delta":1}`, 200)
			updates <- reply{s, e}
		}()
	}
	seen := make(map[int64]bool)
	for range count {
		r := <-updates
		v := r.state.Value
		if r.err != nil || v < 1 || v > count || seen[v] {
			t.Fatalf("update: %+v", r)
		}
		seen[v] = true
	}
	if r := <-woken; r.err != nil || r.state.Value < 1 || r.state.Value > count {
		t.Fatalf("notification: %+v", r)
	}
	if _, err := c.call(ctx, "", `{"delta":9223372036854775807}`, 409); err != nil {
		t.Fatal(err)
	}
	c.waitFor(t, result{Value: count})

	// Reuse one connection. Stop accepting while the second handler is
	// waiting for its body, then let that request finish.
	conn, err := net.DialTimeout("tcp", addr.String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	response := func(want int) []byte {
		t.Helper()
		res, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("response %s %q: %v", res.Status, data, err)
		}
		return data
	}
	fmt.Fprintf(conn, "GET /counter HTTP/1.1\r\nHost: %s\r\n\r\n", addr)
	response(200)
	const body = `{"delta":2}`
	fmt.Fprintf(conn, "POST /counter HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", addr, len(body))
	response(100)
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(5 * time.Second)
	for {
		probe, err := net.DialTimeout("tcp", addr.String(), time.Second)
		if err != nil {
			break
		}
		probe.Close()
		if time.Now().After(until) {
			t.Fatal("listener stayed open")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := io.WriteString(conn, body); err != nil {
		t.Fatal(err)
	}
	var last result
	if err := json.Unmarshal(response(200), &last); err != nil || last != (result{Value: count + 2}) {
		t.Fatalf("drain: %+v %v", last, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("connection close: %v", err)
	}
}

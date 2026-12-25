// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"internal/testenv"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Build from inside GOROOT so the same program can import internal/poll
// under both toolchains. Exercise the unmodified package in ordinary mode.
func TestNetpoll(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"ordinary", nil}, {"ownership", []string{"-ownership"}}, {"debug", []string{"-ownership", "-gcflags=all=-N -l"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"workers", "relay", "interrupt", "serial", "disconnect"} {
				t.Run(name, func(t *testing.T) {
					bin := filepath.Join(t.TempDir(), "app")
					args := append([]string{"build", "-buildvcs=false", "-o", bin}, tc.flags...)
					args = append(args, filepath.Join("testdata", "netpoll", name+".go"))
					build := testenv.Command(t, testenv.GoToolPath(t), args...)
					build.Env = append(build.Environ(), "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0", "GOAMD64=v1")
					if out, err := build.CombinedOutput(); err != nil {
						t.Fatalf("build: %v\n%s", err, out)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					switch name {
					case "workers":
						testAcceptedTCP(t, ctx, bin)
						return
					case "relay":
						testRelay(t, ctx, bin)
						return
					}
					out, err := testenv.CommandContext(t, ctx, bin).CombinedOutput()
					if err != nil || string(out) != "true\n" {
						t.Fatalf("run: %v %q", err, out)
					}
				})
			}
		})
	}
}

// Relay traffic between two peers. Both halves of each socket are in use
// at once. Close the write halves only after checking all the replies.
func testRelay(t *testing.T, ctx context.Context, bin string) {
	deadline, _ := ctx.Deadline()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	cmd := testenv.CommandContext(t, ctx, bin)
	var clients [2]*net.TCPConn
	for i := range clients {
		c, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
		peer, err := l.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		f, err := peer.File()
		peer.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	}
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	r := bufio.NewReader(pipe)
	if line, err := r.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("start: %v %q", err, line)
	}
	var sent [2][]byte
	reply := make([]byte, 4096)
	for round := range 16 {
		for i, c := range clients {
			sent[i] = bytes.Repeat([]byte{byte(i), byte(round)}, len(reply)/2)
			if _, err := c.Write(sent[i]); err != nil {
				t.Fatal(err)
			}
		}
		for i, c := range clients {
			if _, err := io.ReadFull(c, reply); err != nil || !bytes.Equal(reply, sent[1-i]) {
				t.Fatalf("peer %d round %d: reply mismatch, %v", i, round, err)
			}
		}
	}
	for _, c := range clients {
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || string(out) != "131072 true true\n" {
		t.Fatalf("relay: %v %q", err, out)
	}
}

// Unlike the relay, the child owns its listener and creates the
// descriptor state inside each concurrently active handler.
func testAcceptedTCP(t *testing.T, ctx context.Context, bin string) {
	cmd := testenv.CommandContext(t, ctx, bin)
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	r := bufio.NewReader(pipe)
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("listener: %v %q", err, line)
	}
	port, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || port < 1 || port > 65535 {
		t.Fatalf("invalid port %q", line)
	}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	deadline, _ := ctx.Deadline()
	var clients [8]*net.TCPConn
	for i := range clients {
		c, err := net.DialTCP("tcp4", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		clients[i] = c
	}
	exchangeWorkerTCP(t, clients)
	rest, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || string(rest) != "131072\n" {
		t.Fatalf("completion: %q %v", rest, err)
	}
}

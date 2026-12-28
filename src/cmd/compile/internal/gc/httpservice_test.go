// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A buildMode is a way to do without a garbage collector.
type buildMode struct{ tags, setting string }

var (
	// Compiled code releases what has one owner.
	released = buildMode{"goownership.nogc,goownership.heap", "lowerlifetime=2"}
	// Compiled code counts the claims on objects.
	claimed = buildMode{"goownership.nogc,goownership.heap,goownership.claims", "ownclaims=1"}
	// The same for each use of a pointer, however short.
	claimedAll = buildMode{"goownership.nogc,goownership.heap,goownership.claims", "ownclaims=2"}
)

// buildAll runs go build in dir, with this compiler and with the given mode for
// all packages.
func buildAll(t *testing.T, mode buildMode, dir string, args ...string) {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	args = append([]string{"build", "-buildvcs=false", "-tags=" + mode.tags, "-gcflags=all=-d=" + mode.setting,
		"-toolexec=" + testenv.Executable(t)}, args...)
	cmd := testenv.Command(t, testenv.GoToolPath(t), args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GC_TEST_TOOLEXEC=1", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", cmd, err, out)
	}
}

// TestLowerLifetimeCallees checks a program that calls functions of the runtime
// and of the packages that it imports. These have summaries, too.
func TestLowerLifetimeCallees(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the standard library")
	}
	exe := filepath.Join(t.TempDir(), "callees")
	buildAll(t, released, ".", "-o="+exe, "./testdata/callees")
	cmd := testenv.Command(t, exe)
	cmd.Env = append(cmd.Environ(), "GODEBUG=clobberfree=1")
	out, err := cmd.CombinedOutput()
	const want = `itoa true leaves 0
formatInt true leaves 0
clone true leaves 0
cut true leaves 0
`
	if err != nil || string(out) != want {
		t.Errorf("%v\n%s\nwant:\n%s", err, out, want)
	}
}

// liveSource is added to the service by an overlay. For each byte that arrives
// at the socket, it answers with the number of live objects.
const liveSource = `package main

import (
	"fmt"
	"net"
	"os"
	"runtime/debug"
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

//go:linkname ownkept runtime.ownkept
func ownkept() (objects, bytes int64)

func init() {
	ln, err := net.Listen("unix", os.Getenv("OWNLIVE"))
	if err != nil {
		panic(err)
	}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			panic(err)
		}
		var b [1]byte
		for {
			if _, err := c.Read(b[:]); err != nil {
				return
			}
			for range 3 {
				debug.FreeOSMemory() // frees what waits for other goroutines
			}
			objects, _ := ownlive()
			kept, _ := ownkept() // permanent objects
			fmt.Fprintln(c, objects+kept)
		}
	}()
}
`

// TestLowerLifetimeService runs the service with releases.
func TestLowerLifetimeService(t *testing.T) { testService(t, released, 21, 33, 39) }

// TestClaimsService runs the service with claims. A request leaves nothing. The
// objects that a connection leaves are in cycles.
func TestClaimsService(t *testing.T) { testService(t, claimed, 0, 0, 15) }

// testService runs an ordinary HTTP service, which uses package net/http,
// without a garbage collector. It checks that the service works with its own
// client, also if released memory is overwritten, and that requests of the two
// kinds do not leave more objects behind than given.
func testService(t *testing.T, mode buildMode, get, post, connection float64) {
	if testing.Short() {
		t.Skip("compiles net/http")
	}
	service := filepath.Join(testenv.GOROOT(t), "src/cmd/compile/internal/ownership/testdata/compat/httpservice")
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, data, 0o666); err != nil {
			t.Fatal(err)
		}
		return name
	}
	overlay, err := json.Marshal(map[string]map[string]string{
		"Replace": {filepath.Join(service, "live.go"): write("live.go", []byte(liveSource))},
	})
	if err != nil {
		t.Fatal(err)
	}
	unchanged, measured := filepath.Join(dir, "service"), filepath.Join(dir, "measured")
	buildAll(t, mode, service, "-o="+unchanged, ".")
	buildAll(t, mode, service, "-o="+measured, "-overlay="+write("overlay.json", overlay), ".")

	for _, debug := range []string{"", "clobberfree=1"} {
		cmd := testenv.Command(t, testenv.GoToolPath(t), "test", "-count=1", ".", "-service="+unchanged)
		cmd.Dir = service
		cmd.Env = append(cmd.Environ(), "GODEBUG="+debug)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("GODEBUG=%s: %v\n%s", debug, err, out)
		}
	}

	// Lower the limits when the compiler releases more.
	const (
		getRequest  = "GET /counter HTTP/1.1\r\nHost: localhost\r\nUser-Agent: test\r\nAccept: application/json\r\n\r\n"
		postRequest = "POST /counter HTTP/1.1\r\nHost: localhost\r\nUser-Agent: test\r\nContent-Type: application/json\r\nContent-Length: 11\r\n\r\n{\"delta\":1}"
	)
	for _, test := range []struct {
		name, request string
		connect       bool
		limit         float64 // objects for each request
	}{
		{"GET", getRequest, false, get},
		{"POST", postRequest, false, post},
		{"GET with a connection", getRequest, true, connection},
	} {
		if got := leftBy(t, measured, filepath.Join(dir, "live"), test.request, test.connect); got > test.limit+0.1 {
			t.Errorf("each %s leaves %.2f objects, want at most %.0f", test.name, got, test.limit)
		} else {
			t.Logf("each %s leaves %.2f objects", test.name, got)
		}
		os.Remove(filepath.Join(dir, "live"))
	}
}

// leftBy returns the number of objects that a request leaves in the service,
// when it has served enough of them to fill its caches and pools. If connect is
// set, each request has a connection of its own.
func leftBy(t *testing.T, exe, socket, request string, connect bool) float64 {
	t.Helper()
	cmd := testenv.Command(t, exe)
	cmd.Env = append(cmd.Environ(), "OWNLIVE="+socket)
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
		in.Close() // the service ends
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	dial := func(network, addr string) (net.Conn, *bufio.Reader) {
		c, err := net.Dial(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(time.Minute))
		return c, bufio.NewReader(c)
	}
	ctl, answers := dial("unix", socket)
	defer ctl.Close()
	address := strings.TrimSpace(line)
	conn, responses := dial("tcp", address)
	defer func() { conn.Close() }()

	live := func() (objects int64) {
		if _, err := ctl.Write([]byte{0}); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fscanln(answers, &objects); err != nil {
			t.Fatal(err)
		}
		return objects
	}
	serve := func(n int) {
		for range n {
			if connect {
				conn.Close()
				conn, responses = dial("tcp", address)
			}
			if _, err := io.WriteString(conn, request); err != nil {
				t.Fatal(err)
			}
			res, err := http.ReadResponse(responses, nil)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("%s %q: %v", res.Status, data, err)
			}
		}
	}
	const n, half = 1000, 5
	serve(n)
	var counts []int64
	for range 2 * half {
		serve(n)
		counts = append(counts, live())
	}
	t.Logf("live objects after each %d requests: %d", n, counts)
	// Some counts are too high, since the service was still at work.
	return float64(slices.Min(counts[half:])-slices.Min(counts[:half])) / (half * n)
}

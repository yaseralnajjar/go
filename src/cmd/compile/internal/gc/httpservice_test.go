// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// runTool runs a tool for the go command, which has this test as its -toolexec
// program. The compiler that is linked into the test takes the place of the
// installed one.
func runTool(args []string) error {
	cmd := exec.Command(args[0], args[1:]...)
	if strings.TrimSuffix(filepath.Base(args[0]), ".exe") == "compile" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if len(args) == 2 && args[1] == "-V=full" {
			// The go command looks for the results of this compiler by this name.
			f, err := os.Open(exe)
			if err != nil {
				return err
			}
			defer f.Close()
			h := sha256.New()
			if _, err := io.Copy(h, f); err != nil {
				return err
			}
			fmt.Printf("compile version devel buildID=%x\n", h.Sum(nil))
			return nil
		}
		cmd = exec.Command(exe, args[1:]...)
		cmd.Env = append(os.Environ(), "GC_TEST_COMPILE=1")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// buildAll runs go build in dir, with this compiler and with releases in all
// packages.
func buildAll(t *testing.T, dir string, args ...string) {
	t.Helper()
	args = append([]string{"build", "-buildvcs=false", "-tags=goownership.nogc,goownership.heap", "-gcflags=all=-d=lowerlifetime=2",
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
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	exe := filepath.Join(t.TempDir(), "callees")
	buildAll(t, ".", "-o="+exe, "./testdata/callees")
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
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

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
			objects, _ := ownlive()
			fmt.Fprintln(c, objects)
		}
	}()
}
`

// TestLowerLifetimeService runs an ordinary HTTP service, which uses package
// net/http, without a garbage collector and with releases. It checks that the
// service works with its own client, also if released memory is overwritten,
// and that requests do not leave more objects behind than is known.
func TestLowerLifetimeService(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles net/http")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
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
	buildAll(t, service, "-o="+unchanged, ".")
	buildAll(t, service, "-o="+measured, "-overlay="+write("overlay.json", overlay), ".")

	for _, debug := range []string{"", "clobberfree=1"} {
		cmd := testenv.Command(t, testenv.GoToolPath(t), "test", "-count=1", ".", "-service="+unchanged)
		cmd.Dir = service
		cmd.Env = append(cmd.Environ(), "GODEBUG="+debug)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("GODEBUG=%s: %v\n%s", debug, err, out)
		}
	}

	// Lower the limits when the compiler releases more.
	for _, test := range []struct {
		name, request string
		limit         float64 // objects for each request
	}{
		{"GET", "GET /counter HTTP/1.1\r\nHost: localhost\r\nUser-Agent: test\r\nAccept: application/json\r\n\r\n", 23},
		{"POST", "POST /counter HTTP/1.1\r\nHost: localhost\r\nUser-Agent: test\r\nContent-Type: application/json\r\nContent-Length: 11\r\n\r\n{\"delta\":1}", 34},
	} {
		if got := leftBy(t, measured, filepath.Join(dir, test.name), test.request); got > test.limit+0.1 {
			t.Errorf("each %s request leaves %.2f objects, want at most %.0f", test.name, got, test.limit)
		} else {
			t.Logf("each %s request leaves %.2f objects", test.name, got)
		}
	}
}

// leftBy returns the number of objects that a request leaves in the service,
// when it has served enough of them to fill its caches and pools.
func leftBy(t *testing.T, exe, socket, request string) float64 {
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
	conn, responses := dial("tcp", strings.TrimSpace(line))
	defer conn.Close()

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
	const n = 2000
	serve(n / 4)
	before := live()
	serve(n)
	return float64(live()-before) / n
}

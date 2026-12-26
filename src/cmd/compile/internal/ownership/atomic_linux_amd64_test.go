// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

func TestAtomicWorkers(t *testing.T) {
	for _, workload := range []string{"atomic", "typedatomic"} {
		t.Run(workload, func(t *testing.T) {
			src, err := os.ReadFile(filepath.Join("testdata", "bench", workload, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			traceAtomicWorkers(t, string(src))
		})
	}
}

func traceAtomicWorkers(t *testing.T, source string) {
	t.Helper()
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", source)
	app := filepath.Join(dir, "app")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, fail := range []bool{false, true} {
			trace := filepath.Join(t.TempDir(), "trace")
			args := []string{"-f", "-qq", "-e", "trace=clone", "-o", trace}
			if fail {
				args = append(args, "-e", "inject=clone:error=EAGAIN")
			}
			if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("%v fail=%t: %v %s", flags, fail, err, out)
			}
			events, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			n := bytes.Count(events, []byte("clone("))
			failed := bytes.Count(events, []byte("EAGAIN"))
			if fail && (n == 0 || failed != n) || !fail && (n != 3 || failed != 0) {
				t.Fatalf("fail=%t: %s", fail, events)
			}
		}
	}
}

func TestParallelAtomicCapture(t *testing.T) {
	traceAtomicWorkers(t, `package main
import "sync/atomic"
func main() {
	var total atomic.Int64
	done:=make(chan int)
	for i:=range 4 {
		go func() {
			for range 1<<20 {total.Add(int64(i+1))}
			done<-i
		}()
	}
	for range 4 {<-done}
	if total.Load()==10*(1<<20) {println("ok")}
}`)
}

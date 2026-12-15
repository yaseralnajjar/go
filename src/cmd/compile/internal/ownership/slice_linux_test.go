// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Account for each mapping by address and its original byte count, including
// when a resize moves it and when the kernel declines to grow the mapping.
func TestOwnedAppendMappings(t *testing.T) {
	dir := setup(t)
	trace := sliceTrace(t, dir)

	src, err := filepath.Abs("testdata/bench/append/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := build(t, dir, "-ownership", src); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	// This workload fits in one group of pool pages. Repeating it also
	// detects failure to release an earlier group on scope exit.
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace=mmap,mremap,munmap", filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("pooled workload: %v %q", err, out)
	}
	if data, err := os.ReadFile(trace); err != nil || len(data) != 0 {
		t.Fatalf("unexpected mappings: %v\n%s", err, data)
	}

	// Grow beyond the pool and through several private mapping sizes.
	write(t, dir, "main.go", `package main
func run() int {
	var s []int
	for i:=range 32768{s=append(s,i)}
	sum:=0
	for _,v:=range s{sum+=v}
	return sum
}
func main(){
	for range 128{if run()!=32768*32767/2{return}}
	println("ok")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build large workload: %v\n%s", err, out)
	}
	traceResizes(t, dir, trace, "native", "ENOMEM", "EPERM", "ENOSYS", "EFAULT", "EINVAL")
	for _, op := range []string{"mmap", "munmap"} {
		t.Run(op+"_failure", func(t *testing.T) {
			args := []string{"-qq", "-o", trace, "-e", "trace=" + op, "-e", "inject=" + op + ":error=ENOMEM:when=1", filepath.Join(dir, "app")}
			out, err := testenv.Command(t, "strace", args...).CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("expected ownership fatal exit: %v %q", err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), op+"(") || !strings.Contains(string(data), "-1 ENOMEM") {
				t.Fatalf("missing syscall failure: %s", data)
			}
		})
	}

}

func checkSliceMappings(t *testing.T, trace, errno string) {
	t.Helper()
	live := make(map[string]string)
	resizes := 0
	for line := range strings.SplitSeq(strings.TrimSpace(trace), "\n") {
		call, rest, _ := strings.Cut(line, "(")
		rawArgs, result, _ := strings.Cut(rest, ")")
		args := strings.Split(rawArgs, ", ")
		fields := strings.Fields(result)
		if len(args) < 2 || len(fields) < 2 || fields[0] != "=" {
			t.Fatalf("unexpected trace: %s", line)
		}
		addr, size := fields[1], args[1]
		switch call {
		case "mmap":
		case "mremap", "munmap":
			if live[args[0]] != size {
				t.Fatalf("no matching live mapping: %s", line)
			}
			if call == "munmap" {
				if addr != "0" {
					t.Fatal(line)
				}
				delete(live, args[0])
				continue
			}
			resizes++
			if addr == "-1" {
				if len(fields) < 3 || errno != "native" && fields[2] != errno {
					t.Fatal(line)
				}
				continue // failed resize preserves the original mapping
			}
			if errno != "native" || len(args) != 4 {
				t.Fatal(line)
			}
			delete(live, args[0])
			size = args[2]
		default:
			t.Fatalf("unexpected syscall: %s", line)
		}
		if !strings.HasPrefix(addr, "0x") || live[addr] != "" {
			t.Fatalf("invalid new mapping: %s", line)
		}
		live[addr] = size
	}
	if resizes == 0 || len(live) != 0 {
		t.Fatalf("%d resize attempts, remaining mappings %v", resizes, live)
	}
}

// Cross the span boundary with two-word elements. A failed resize must
// retain the old array until the new copy is ready. Each exit releases
// its backing without destroying the shared string bytes.
func TestStringListMappings(t *testing.T) {
	dir := setup(t)
	trace := sliceTrace(t, dir)
	write(t, dir, "main.go", `package main
import "strconv"
func fill(x string, early bool) int {
	var a []string
	for i:=range 32768 {
		a=append(a,"",x)
		if early && i==16383{return len(a)}
	}
	n:=0
	for _,v:=range a{n+=len(v)}
	return n
}
func main(){
	for i:=range 8{
		x:=strconv.Itoa(40+i)
		if fill(x,true)!=32768 || fill(x,false)!=65536{return}
	}
	println("ok")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	traceResizes(t, dir, trace, "native", "ENOMEM")
}

func sliceTrace(t *testing.T, dir string) string {
	t.Helper()
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	probe := testenv.Command(t, "strace", "-qq", "-e", "inject=mremap:error=ENOMEM", "-o", trace, "true")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("requires ptrace and strace fault injection: %v\n%s", err, out)
	}

	return trace
}

func traceResizes(t *testing.T, dir, trace string, errors ...string) {
	t.Helper()
	for _, errno := range errors {
		t.Run(errno, func(t *testing.T) {
			args := []string{"-qq", "-o", trace, "-e", "trace=mmap,mremap,munmap"}
			if errno != "native" {
				args = append(args, "-e", "inject=mremap:error="+errno)
			}
			args = append(args, filepath.Join(dir, "app"))
			if out, err := testenv.Command(t, "strace", args...).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("traced workload: %v %q", err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			checkSliceMappings(t, string(data), errno)
		})
	}
}

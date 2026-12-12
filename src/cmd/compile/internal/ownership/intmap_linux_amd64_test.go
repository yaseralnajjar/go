// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each iteration creates and drops a distinct table. A blocked worker keeps
// its final table alive until main returns and cancellation unwinds the site.
func TestIntegerMapWorkerCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                string
		count, cells, pages int
	}{
		{"cell", 2, 1, 0}, {"page", 33, 0, 1}, {"mapping", 513, 0, 0},
	} {
		for _, exchange := range []string{"c<-len(m)", "<-c"} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, exchange), func(t *testing.T) {
				dir := setup(t)
				src := fmt.Sprintf(`package main
func worker(c chan int){
	for round:=range 5{
		m:=make(map[int]int)
		for i:=range %d{m[i]=i+round}
		if round<3{continue}
		if round==3{break}
	}
	m:=make(map[int]int);for i:=range %d{m[i]=i}
	c<-m[%d];%s
}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==%d{println("pass")}}
`, tc.count, tc.count, tc.count-1, exchange, tc.count-1)
				write(t, dir, "main.go", src)
				for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
					if out, err := build(t, dir, flags...); err != nil {
						t.Fatalf("build %v: %v %s", flags, err, out)
					}
					app := filepath.Join(dir, "app")
					checkWorkerPools(t, app, tc.cells, tc.pages)
					if tc.count != 513 {
						continue
					}
					testenv.MustHaveExecPath(t, "strace")
					path := filepath.Join(dir, "trace")
					if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", path, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
						t.Fatalf("trace: %v %s", err, out)
					}
					// Four loop-local tables and the suspended table each grow
					// through four private mappings from 6 KiB to 48 KiB.
					checkWorkerMappings(t, path, 20, 1)
				}
			})
		}
	}
}

func TestIntegerMapAllocationFailures(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	write(t, dir, "main.go", `package main
func main(){m:=make(map[int]int);for i:=range 513{m[i]=i};if len(m)==513{println("pass")}}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	elf, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", app).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{" T runtime.mallocgc", " T runtime.gcStart", " T runtime.morestack", " T runtime.mapassign", " T internal/runtime/maps."} {
		if strings.Contains(string(elf), name) {
			t.Fatalf("unexpected map dependency %s", name)
		}
	}
	for _, op := range []string{"mmap", "munmap"} {
		t.Run(op, func(t *testing.T) {
			path := filepath.Join(dir, op+".trace")
			args := []string{"-qq", "-o", path, "-e", "trace=" + op}
			if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("reference: %v %s", err, out)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			match := ", 24576)"
			if op == "mmap" {
				match = "NULL, 49152,"
			}
			n := 0
			found := false
			for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
				if strings.HasPrefix(line, op+"(") {
					n++
					if strings.Contains(line, match) {
						found = true
						break
					}
				}
			}
			if !found {
				t.Fatalf("missing growth syscall: %s", data)
			}
			args = append(args, "-e", fmt.Sprintf("inject=%s:error=ENOMEM:when=%d", op, n), app)
			out, err := testenv.Command(t, "strace", args...).CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("injected failure: %v %q", err, out)
			}
			data, err = os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "ENOMEM") {
				t.Fatalf("missing injected failure: %v %s", err, data)
			}
		})
	}
}

func TestIntegerMapSuspendedOwners(t *testing.T) {
	for _, tc := range []struct {
		name, worker string
		cells        int
	}{
		{"both live", "m:=make(map[int]int);m[7]=3;c<-m[7];<-c;if m[7]!=3{println(\"bad\")}", 2},
		{"worker cleared", "m:=make(map[int]int);m[7]=3;v:=m[7];clear(m);c<-v;<-c", 1},
		{"before worker make", "c<-3;<-c;m:=make(map[int]int);m[7]=3", 1},
		{"after worker scope", "v:=0;if true{m:=make(map[int]int);m[7]=3;v=m[7]};c<-v;<-c", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc worker(c chan int){"+tc.worker+"}\n"+`func main(){
				c:=make(chan int);go worker(c);m:=make(map[int]int);m[7]=4
				r:=<-c;if r+m[7]==7{println("pass")}
			}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.cells, 0)
			}
		})
	}
}

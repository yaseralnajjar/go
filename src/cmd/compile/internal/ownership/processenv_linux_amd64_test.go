// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProcessEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "os"
func init(){println(os.Getenv("EARLY"))}
func read(c chan int){
	v,ok:=os.LookupEnv("EMPTY")
	if ok && v==""{c<-1}else{c<-0}
}
func main(){
	c:=make(chan int)
	go read(c)
	empty:=<-c
	x,ok:=os.LookupEnv("X")
	if ok{println(x)}
	y,found:=os.LookupEnv("MISSING")
	if !found && y=="" && os.Getenv("")=="" && os.Getenv("X=a")==""{println(empty)}
	println(os.Getenv("BYTES"))
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		for _, tc := range []struct {
			env  []string
			want string
		}{
			{[]string{}, "\n0\n\n"},
			{[]string{"X=a=b", "EMPTY=", "EARLY=before", "BYTES=\xff\nπ"}, "before\na=b\n1\n\xff\nπ\n"},
			{[]string{"EARLY=initial", "X=first", "X=second", "EMPTY", "=bad", "X=a=b"}, "initial\nfirst\n0\n\n"},
			{[]string{"X=" + strings.Repeat("v", 1<<16)}, "\n" + strings.Repeat("v", 1<<16) + "\n0\n\n"},
		} {
			// os/exec deduplicates keys. Pass the original vector to execve
			// so the test can distinguish the first and last occurrences.
			output := filepath.Join(dir, "result")
			f, err := os.Create(output)
			if err != nil {
				t.Fatal(err)
			}
			p, err := os.StartProcess(filepath.Join(dir, "app"), []string{"app"}, &os.ProcAttr{Env: tc.env, Files: []*os.File{nil, nil, f}})
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			if state, err := p.Wait(); err != nil || !state.Success() {
				t.Fatalf("%v: %v %v", flags, state, err)
			}
			data, err := os.ReadFile(output)
			if err != nil || string(data) != tc.want {
				t.Fatalf("%v: %v, got %d bytes %.60q, want %d bytes %.60q", flags, err, len(data), data, len(tc.want), tc.want)
			}
		}
	}
}

func TestProcessSecureEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "os"
func main(){println(os.Getenv("GOTRACEBACK"))}`)
	overlay := runtimeSourceOverlay(t, "ownership_args_linux_amd64.go", [2]string{"return n, *(*uintptr)(add(p, word)) == 1", "return n, true"})
	if out, err := build(t, dir, "-ownership", overlay); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, values := range [][]string{{}, {"GOTRACEBACK=all"}, {"OTHER=1", "GOTRACEBACK=single"}} {
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Env = values
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "none\n" {
			t.Fatalf("%v: %v %q", values, err, out)
		}
	}
}

func TestProcessTableLifetime(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires strace and ptrace: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		name, source, want string
		sizes              []int
	}{
		{"unused", `import _ "os"
func main(){}`, "", nil},
		{"arguments", `import "os"
func main(){println(len(os.Args))}`, "3\n", []int{48}},
		{"map key", `import "os"
func main(){
	if len(os.Args) < 2{return}
	m:=make(map[string]int)
	m[os.Args[1]]++
	println(m[os.Args[1]])
}`, "1\n", []int{48}},
		{"environment", `import "os"
func main(){println(os.Getenv("A"))}`, "one\n", []int{32}},
		{"both", `import "os"
func main(){println(len(os.Args),os.Getenv("B"))}`, "3 two\n", []int{48, 32}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.source)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			cmd := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap", "-o", trace, filepath.Join(dir, "app"), strings.Repeat("x", 8193), "y")
			cmd.Env = []string{"A=one", "B=two"}
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v: %q", err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			if len(data) == 0 {
				lines = nil
			}
			if len(lines) != 2*len(tc.sizes) {
				t.Fatalf("unexpected table mappings:\n%s", data)
			}
			for i, size := range tc.sizes {
				_, addr, ok := strings.Cut(lines[i], "= ")
				release := lines[len(lines)-1-i]
				if !ok || !strings.HasPrefix(addr, "0x") || !strings.HasPrefix(lines[i], fmt.Sprintf("mmap(NULL, %d, ", size)) ||
					!strings.HasPrefix(release, fmt.Sprintf("munmap(%s, %d)", addr, size)) || !strings.HasSuffix(release, "= 0") {
					t.Fatalf("mismatched table lifetime:\n%s", data)
				}
			}
		})
	}
}

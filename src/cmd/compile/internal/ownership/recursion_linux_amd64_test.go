// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each active frame lends an interior pointer to its child. Reading it
// after returning also checks that growth preserves outstanding borrows.
const recursiveStack = `package main
func walk(n int, p *int) int{
	if n<=0{return *p}
	var a [128]int
	a[37]=n
	v:=walk(n-1,&a[37])
	return v+a[37]+*p
}
`

func TestRecursiveStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){
	x:=0
	if walk(400,&x)==160400 && walk(400,&x)==160400 { println("pass") }
}`)
	checkProfiles(t, dir, "pass\n")
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace, app).CombinedOutput()
	if err != nil || string(out) != "pass\n" {
		t.Fatalf("trace: %v %q", err, out)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	const total = 2 * ownershipabi.MaxStackSize
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 5 || !strings.HasPrefix(lines[0], fmt.Sprintf("mmap(NULL, %d, ", total)) {
		t.Fatalf("missing stack reservation or growth: %s", data)
	}
	var base uintptr
	fields := strings.Fields(lines[0])
	if _, err := fmt.Sscanf(fields[len(fields)-1], "0x%x", &base); err != nil {
		t.Fatal(err)
	}
	match := func(i int, want string) {
		t.Helper()
		if !strings.HasPrefix(lines[i], want) || !strings.HasSuffix(lines[i], "= 0") {
			t.Fatalf("line %d: %q, want %q", i, lines[i], want)
		}
	}
	size := ownershipabi.StackSize
	match(1, fmt.Sprintf("mprotect(%#x, %d, PROT_NONE)", base, total-size))
	for i := 2; i < len(lines)-1; i++ {
		if size >= ownershipabi.MaxStackSize {
			t.Fatalf("grew through guard: %s", data)
		}
		match(i, fmt.Sprintf("mprotect(%#x, %d, PROT_READ|PROT_WRITE)", base+uintptr(total-2*size), size))
		size *= 2
	}
	match(len(lines)-1, fmt.Sprintf("munmap(%#x, %d)", base, total))
	// A failed extension must stop before the next frame is entered.
	out, err = testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "inject=mprotect:error=ENOMEM:when=2", app).CombinedOutput()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || len(out) != 0 {
		t.Fatalf("failed growth: %v %q", err, out)
	}
}

func TestRecursiveStackLimit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){x:=0;_=walk(100000,&x);println("bad")}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || len(out) != 0 {
			t.Fatalf("stack limit: %v %q", err, out)
		}
	}
}

func TestRecursiveStackWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func w(c chan int){x:=0;c<-walk(400,&x)}
func main(){c:=make(chan int);go w(c);if <-c==160400 {println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecursiveStackOwners(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func cell(i int)*int{p:=new(int);*p=i;return p}
func inc(p *int){*p++}
func Sum(n int,x int)int{
	if n<=0{return x}
	p:=cell(n)
	defer inc(p)
	return Sum(n-1,x)+*p
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Sum(1600,3)==1280803{println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecursiveStackReservations(t *testing.T) {
	for _, tc := range []struct {
		name, main, worker string
		grow               [2]bool
	}{
		{"worker", "160400", "walk(400,&x)", [2]bool{false, true}},
		{"main", "walk(400,&x)", "160400", [2]bool{true, false}},
		{"both", "walk(400,&x)", "walk(400,&x)", [2]bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recursiveStack+`
func w(c chan int){x:=0;_=x;c<-`+tc.worker+`}
func main(){x:=0;_=x;c:=make(chan int);go w(c);v:=`+tc.main+`;if <-c==v{println("pass")}}
`)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			app := filepath.Join(dir, "app")
			checkStackBudgets(t, app, [2]int{ownershipabi.StackSize, ownershipabi.StackSize}, tc.grow)
			if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("growth: %v %q", err, out)
			}
		})
	}
}

// An older frame and its owner must survive extensions, and each page
// must be unmapped on its own return before main writes the result.
func TestRecursiveStackRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(n int,from *[1024]int)int{
	if n<=0{return from[0]}
	var frame [1024]int
	frame[0]=n
	p:=leaf.New(n)
	value:=sum(n-1,&frame)
	return value+p[0]+from[0]
}
func main(){
	var root [1024]int
	if sum(4,&root)==20{println("pass")}
}`)
	const page = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", 2*ownershipabi.MaxStackSize, page, page, page, page)
	}
}

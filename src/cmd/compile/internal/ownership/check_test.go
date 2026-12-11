// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func setup(t *testing.T) string {
	t.Helper()
	testenv.MustHaveGoBuild(t)
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("ownership runtime requires linux/amd64")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.org/check\ngo 1.27\n")
	return dir
}

func write(t *testing.T, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0666); err != nil {
		t.Fatal(err)
	}
}

func build(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"build", "-buildvcs=false", "-o", "app"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOAMD64=v1", "GOFLAGS=", "CGO_ENABLED=0", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestOwnershipProgram(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data/data.go", `package data
type Pair struct { X, Y int }
func Fresh(i int) *Pair {
	p := new(Pair)
	p.X = i
	p.Y = i+1
	q := p
	return q
}
func Sum(p *Pair) int { return p.X+p.Y }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/data"
import "cmp"
func choose(i int) *data.Pair {
	first := data.Fresh(i)
	second := data.Fresh(i+1)
	if i == 0 { return first }
	return second
}
func accumulate(v []int) int {
	sum := 0
	for i := range v {
		p := choose(i)
		if i == 3 { break }
		if i == 1 { continue }
		v[i] = data.Sum(p)
		sum += v[i]
	}
	return sum
}
func add[T ~int](a, b T) T { return a+b }
func runClosure() int {
	x := 3
	p := new(int)
	*p = 2
	func() { x += *p; *p = 5 }()
	return add(x,*p)
}
func shadow(i int) int {
	p := data.Fresh(1)
	if i > 0 {
		p := data.Fresh(i)
		q := p
		if q.X > 10 { return q.X }
	}
	return p.X
}
func early() int {
	p := choose(2)
	return data.Sum(p)
}
func main() {
	s := make([]int,8)
	var a [8]int
	if accumulate(s) == 8 && accumulate(a[:]) == 8 && early() == 7 && s[2] == 7 && a[1] == 0 && runClosure() == 10 && cmp.Or(s...) == 1 && shadow(4)==1 && shadow(11)==11 { println("pass") }
}
`)
	for _, flag := range []string{"-ownership", "", "-ownership"} { // exercise build cache transitions
		var args []string
		if flag != "" {
			args = append(args, flag)
		}
		out, err := build(t, dir, args...)
		if err != nil {
			t.Fatalf("build %q: %v\n%s", flag, err, out)
		}
		app := filepath.Join(dir, "app")
		binary, err := elf.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		syms, err := binary.Symbols()
		binary.Close()
		if err != nil {
			t.Fatal(err)
		}
		names := make(map[string]bool)
		for _, sym := range syms {
			names[sym.Name] = true
		}
		for _, name := range []string{"runtime.gcStart", "runtime.main", "runtime.mallocgc"} {
			if names[name] != (flag == "") {
				t.Fatalf("build %q: unexpected presence of %s: %v", flag, name, names[name])
			}
		}
		for _, name := range []string{"runtime.ownershipAlloc", "runtime.ownershipFree", "_rt0_amd64_linux_ownership"} {
			if names[name] != (flag != "") {
				t.Fatalf("build %q: unexpected presence of %s: %v", flag, name, names[name])
			}
		}
		cmd := testenv.Command(t, app)
		cmd.Env = append(cmd.Environ(), "GOGC=1", "GOMEMLIMIT=1MiB")
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %q: %v, %q", flag, err, out)
		}
	}
	// A checked package cannot consume ordinary import data, even when
	// the only import is blank and no call site survives dead-code removal.
	for _, flags := range []string{"-gcflags=-ownership", "-gcflags=example.org/check/data=-ownership"} {
		out, err := build(t, dir, flags)
		if err == nil || !strings.Contains(out, "ownership:") {
			t.Fatalf("mixed build %s: %v\n%s", flags, err, out)
		}
	}
	write(t, dir, "main.go", "package main\nimport _ \"example.org/check/data\"\nfunc main() {}")
	if out, err := build(t, dir, "-gcflags=-ownership"); err == nil || !strings.Contains(out, "requires checked import") {
		t.Fatalf("blank mixed import: %v\n%s", err, out)
	}
}

func TestRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, message string }{
		{"use_after_move", "func main(){ p:=new(int); q:=p; *q=1; *p=2 }", "live owner"},
		{"move_twice", "func main(){ p:=new(int); q:=p; r:=p; *q=1; *r=2 }", "cannot move"},
		{"conditional_move", "func f(b bool){ p:=new(int); if b { q:=p; *q=1 } }; func main(){f(true)}", "cannot move"},
		{"return_borrow", "func f(p *int)*int{return p}; func main(){}", "cannot return"},
		{"return_stack", "func f()*int{var x int; return &x}; func main(){}", "cannot return"},
		{"move_borrow", "func f(p *int){q:=p; *q=1}; func main(){}", "cannot move"},
		{"captured_borrow", "func f(p *int){ func(q *int){*p = *q}(p) }; func main(){}", "overlapping"},
		{"moved_capture", "func main(){p:=new(int); q:=p; func(){*p=1}(); *q=2}", "live owner"},
		{"duplicate_borrow", "func f(a,b *int){}; func main(){var x int; f(&x,&x)}", "overlapping"},
		{"slice_overlap", "func f(a,b []int){}; func main(){var x [8]int; f(x[:4],x[2:])}", "overlapping"},
		{"field_overlap", "type S struct{a,b int}; func f(a,b *int){}; func main(){p:=new(S); f(&p.a,&p.b)}", "overlapping"},
		{"dropped_result", "func f()*int{return new(int)}; func main(){f()}", "discarded owner"},
		{"zero_size", "func f()*struct{}{return new(struct{})}; func main(){}", "zero-sized"},
		{"nil_binding", "func main(){var p *int; *p=3}", "pointer binding"},
		{"unchecked_index", "func f(i int,s []int)int{return s[i]}; func main(){a:=make([]int,1); _=f(2,a)}", "ownership:"},
		{"unchecked_shift", "func f(i int)int{return 1<<i}; func main(){_=f(-1)}", "ownership:"},
		{"implicit_heap", "func use(a *[16<<20]byte){a[1]=2}; func main(){var a [16<<20]byte; use(&a)}", "ownership:"},
		{"slice_return", "func f(s []int)[]int{return s}; func main(){}", "slice borrow"},
		{"global", "var p *int; func main(){p=new(int)}", "package variables"},
		{"init", "func init(){println(\"init\")}; func main(){}", "initializer"},
		{"go", "func f(){}; func main(){go f()}", "ownership:"},
		{"channel", "func main(){c:=make(chan int,1); c<-1}", "ownership:"},
		{"map", "func main(){m:=make(map[int]int); m[1]=2}", "ownership:"},
		{"interface", "func f(x any){}; func main(){f(1)}", "ownership:"},
		{"closure", "func main(){x:=1; f:=func(){x++}; f()}", "ownership:"},
		{"panic", "func main(){panic(1)}", "ownership:"},
		{"defer", "func f(){}; func main(){defer f()}", "ownership:"},
		{"unsafe", "import \"unsafe\"; func main(){_=unsafe.Sizeof(1)}", "unsupported"},
		{"runtime", "import \"runtime\"; func main(){runtime.GC()}", "unsupported"},
		{"recursion", "func f(x int)int{if x==0{return 0};return x+f(x-1)};func main(){_=f(3)}", "nosplit stack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.code+"\n")
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, tc.message) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection containing %q: %v\n%s", tc.message, err, out)
			}
		})
	}
	write(t, dir, "main.go", "package main\nfunc main(){}")
	for _, flags := range [][]string{{"-ownership", "-gcflags=-B"}, {"-ownership", "-buildmode=pie"}, {"-ownership", "-cover"}, {"-ownership", "-ldflags=-E=main.main"}} {
		out, err := build(t, dir, flags...)
		if err == nil || !strings.Contains(out, "ownership") {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
	}
}

func TestRuntimeSelection(t *testing.T) {
	dir := setup(t)
	// In shared build mode the linker roots all runtime text symbols.
	// Even a dormant reference from the freestanding entry to main.main
	// would stop ordinary shared libraries from linking.
	list := testenv.Command(t, testenv.GoToolPath(t), "list", "-f", "{{.GoFiles}} {{.SFiles}}", "runtime")
	list.Dir = dir
	list.Env = append(list.Environ(), "GOFLAGS=", "GOWORK=off")
	if out, err := list.CombinedOutput(); err != nil || strings.Contains(string(out), "ownership_linux_amd64") {
		t.Fatalf("ordinary runtime sources: %v\n%s", err, out)
	}
	write(t, dir, "main.go", "package main\nfunc main(){}")
	if out, err := build(t, dir, "-gcflags=-ownership"); err == nil || !strings.Contains(out, "requires the ownership runtime") {
		t.Fatalf("checked object with ordinary runtime: %v\n%s", err, out)
	}
}

func TestAssemblyRejected(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nfunc main(){}")
	write(t, dir, "external.s", "// Assembly input\n")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "complete Go sources") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Keep more small allocations live than fit in the pool. Each value must
// retain its contents independently and be zero on the next acquisition.
func TestPoolOverflow(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
func cell() *[64]byte { return new([64]byte) }
func check() bool {
`)
	const count = 66
	for i := 0; i < count; i++ {
		fmt.Fprintf(&src, "p%d:=cell(); if p%d[63]!=0 { return false }; p%d[63]=%d\n", i, i, i, i+1)
	}
	for i := 0; i < count; i++ {
		fmt.Fprintf(&src, "if p%d[63]!=%d {return false}\n", i, i+1)
	}
	src.WriteString("return true }\nfunc main(){ for i:=0;i<32;i++ {if !check(){return}}; println(\"pass\") }")
	write(t, dir, "main.go", src.String())
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("%v %q", err, out)
	}
}

// Without any unmapping this loop would require 128 MiB. The checked
// program has no collector and only needs one page-sized owner at a time.
func TestBoundedLiveMemory(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page()*[4096]byte{return new([4096]byte)}
func main(){
	for i:=0;i<32768;i++ {
		p:=page()
		if p[0]!=0 {println("dirty"); return}
		p[0]=42
		if i%2==0 {continue}
	}
	println("pass")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}

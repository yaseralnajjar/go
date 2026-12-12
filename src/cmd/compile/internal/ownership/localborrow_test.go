// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const scalarAccess = `package leaf
func Read(p *int)int{return *p}
func Add(p *int,v int) int{*p+=v;return *p}
func Sum(p,q *int)int{return *p+*q}
func Update(p,q *int)int{*p+=*q;return *p}
`

const scalarBorrows = `package main
import "example.org/check/leaf"
func snapshot(n *int, v int){*n=v}
func delayed()(n int){x:=7;p:=&x;defer snapshot(&n,*p);*p=8;return x}
func branch(n int)int{
	x:=n
	if n<0 {return 0} else if p:=&x; *p==2{*p++;return x}
	return x
}
func run()bool{
	x:=21
	p:=&x
	q:=&x
	if *p+leaf.Read(p)!=42 || leaf.Sum(p,q)!=42 || leaf.Sum(p,&x)!=42{return false}
	y:=2
	if leaf.Update(p,&y)!=23{return false}
	*p=20
	x++
	if *q!=21{return false}
	{ x:=3;q:=&x;*q+=2;if x!=5{return false} }
	return *p==21 && branch(2)==3 && branch(-1)==0 && delayed()==7
}
func main(){if run(){println("pass")}}`

func TestLocalScalarBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", scalarBorrows)
	compareOutputs(t, dir, "pass\n")
}

func TestNamedLocalScalarBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Gate bool
type Delta int16
func invert(p *Gate){*p=!*p}
func step(p *Delta){*p+=3}
func main(){
	var g Gate
	var b *Gate = &g
	invert(b)
	d:=Delta(7)
	var p = &d
	step(p)
	if *b && *p==10 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestLocalScalarBorrowPositions(t *testing.T) {
	dir := setup(t)
	const prefix = `package main
func use(p *int,n int){*p=n}
func relay(p *int)*int{return p}
func main(){
	x:=21
	p:=&x
`
	for _, tc := range []struct{ stmt, want string }{
		{"\tuse(relay(&x), *p)", "main.go:7:17: ownership: sibling computation"},
		{"\tdefer use(p, 0)", "main.go:7:11: ownership: local pointer borrow"},
	} {
		write(t, dir, "main.go", prefix+tc.stmt+"\n}")
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("want %q: %v\n%s", tc.want, err, out)
		}
	}
}

// Every closure has its own borrowed slot. Verification of the outer
// function's assignment graph also covers these inner declarations.
func TestNestedLocalScalarBorrows(t *testing.T) {
	dir := setup(t)
	body := "return 0"
	for range 12 {
		body = "x:=1;p:=&x;return *p+func()int{" + body + "}()"
	}
	write(t, dir, "main.go", "package main\nfunc f()int{"+body+"}\nfunc main(){if f()==12{println(\"pass\")}}")
	compareOutputs(t, dir, "pass\n")
}

// The optimized compiler removes the assignment to f. Its literal and the
// nested immediately called literal can still have package function entries.
func TestDiscardedClosureLocalBorrows(t *testing.T) {
	dir := setup(t)
	const head = "package main\nconst debug = false\nfunc main(){\n"
	for _, body := range []string{
		"f:=func()int{x:=1;p:=&x;return *p}",
		"f:=func()int{x:=1;p:=&x;return *p+func()int{y:=2;q:=&y;return *q}()}",
	} {
		write(t, dir, "main.go", head+body+"\nif debug { println(f()) };println(\"pass\")}")
		for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build %v: %v\n%s", flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("run %v: %v %q", flags, err, out)
			}
		}
	}
}

func TestLocalScalarBorrowCaptureDiagnostics(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	var src strings.Builder
	src.WriteString("package p\nfunc f(){\n")
	for i := range 16 {
		fmt.Fprintf(&src, "\tx%d:=1; p%d:=&x%d\n", i, i, i)
		fmt.Fprintf(&src, "\tf%d:=func()int{return x%d}; _=*p%d+f%d()\n", i, i, i, i)
	}
	write(t, dir, "probe.go", src.String()+"}\n")
	var first string
	for i := range 4 {
		out, err := run(goTool, "tool", "compile", "-p", "p", "-complete", "-ownership", "-o", "bad.a", "probe.go")
		if err == nil || !strings.Contains(out, "probe.go:4:6: ownership: local pointer borrow and its scalar root cannot be captured") {
			t.Fatalf("missing error at first capturing literal: %v\n%s", err, out)
		}
		if i == 0 {
			first = out
		} else if first != out {
			t.Fatalf("capture diagnostics changed between compilations:\n%s\n%s", first, out)
		}
	}
}

func TestLocalScalarBorrowStackBudget(t *testing.T) {
	dir := setup(t)
	for _, count := range []int{64, 1024} {
		var src strings.Builder
		src.WriteString("package main\n//go:noinline\nfunc read(p *int)int{return *p}\nfunc sum()int{\n")
		for i := range count {
			fmt.Fprintf(&src, "x%d:=1;p%d:=&x%d\n", i, i, i)
		}
		src.WriteString("total:=0\n")
		for i := range count {
			fmt.Fprintf(&src, "total+=read(p%d)\n", i)
		}
		fmt.Fprintf(&src, "return total}\nfunc main(){if sum()==%d{println(\"pass\")}}", count)
		write(t, dir, "main.go", src.String())
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			out, err := build(t, dir, flags...)
			if count == 64 {
				if err != nil {
					t.Fatalf("guarded stack: %v\n%s", err, out)
				}
				if b, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(b) != "pass\n" {
					t.Fatalf("run: %v %q", err, b)
				}
			} else if err == nil || !strings.Contains(out, "call chain exceeds the 16384-byte main stack") {
				t.Fatalf("over-budget: %v\n%s", err, out)
			}
		}
	}
}

func TestLocalScalarBorrowLoops(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ version, body string }{
		{"1.21", "for i:=0;i<4;i++{p:=&i;s+=*p}"},
		{"1.22", "for i:=0;i<4;i++{p:=&i;s+=*p}"},
		{"1.22", "for i:=range 4{p:=&i;s+=*p}"},
	} {
		write(t, dir, "go.mod", "module example.org/check\n\ngo "+tc.version+"\n")
		write(t, dir, "main.go", "package main\nfunc main(){s:=0;"+tc.body+";if s==6{println(\"pass\")}}")
		compareOutputs(t, dir, "pass\n")
	}
}

func TestLocalScalarBorrowRejections(t *testing.T) {
	dir := setup(t)
	const pre = `package main
func read(p *int)int{return *p}
func write(p,q *int)int{*p++;return *q}
func keep(p *int)*int{return p}
func use(p *int,n int){*p=n}
type Ref *int
`
	const use = "local pointer borrow requires a dereference or a direct call argument"
	const capture = "local pointer borrow and its scalar root cannot be captured"
	for _, tc := range []struct{ name, code, want string }{
		{"exclusive root", "func main(){x:=1;p:=&x;_=write(p,&x)}", "overlapping exclusive borrows"},
		{"exclusive aliases", "func main(){x:=1;p:=&x;q:=&x;_=write(p,q)}", "overlapping exclusive borrows"},
		{"relay sibling load", "func main(){x:=1;p:=&x;use(keep(&x),*p)}", "sibling computation"},
		{"relay sibling call", "func main(){x:=1;p:=&x;use(keep(&x),read(p))}", "sibling computation"},
		{"copy", "func main(){x:=1;p:=&x;q:=p;_=*q}", use},
		{"return", "func f()*int{x:=1;p:=&x;return p};func main(){_=f()}", use},
		{"rebind", "func main(){x:=1;y:=2;p:=&x;p=&y;_=*p}", use},
		{"address", "func main(){x:=1;p:=&x;_=**(&p)}", use},
		{"address of dereference", "func main(){x:=1;p:=&x;defer read(&*p)}", use},
		{"conversion", "func main(){x:=1;p:=&x;_=*Ref(p)}", use},
		{"relay", "func main(){x:=1;p:=&x;_=*keep(p)}", use},
		{"defer", "func main(){x:=1;p:=&x;defer read(p)}", use},
		{"goroutine", "func main(){x:=1;p:=&x;go read(p)}", use},
		{"send", "func main(){x:=1;p:=&x;c:=make(chan *int,1);c<-p}", use},
		{"compare", "func main(){x:=1;p:=&x;if p==nil{return}}", use},
		{"captured pointer", "func main(){x:=1;p:=&x;f:=func()int{return *p};_=f()}", capture},
		{"captured root", "func main(){x:=1;p:=&x;f:=func()int{return x};_=*p+f()}", capture},
		{"transitive capture", "func main(){x:=1;p:=&x;f:=func()int{return func()int{return x}()};_=*p+f()}", capture},
		{"for initializer", "func main(){x:=1;for p:=&x;*p<2;*p++{}}", "local pointer borrow requires a lexical binding"},
		{"field root", "func main(){var x struct{v int};p:=&x.v;_=*p}", "pointer binding requires a fresh owner"},
		{"parameter root", "func f(x int)int{p:=&x;return *p};func main(){_=f(1)}", "pointer binding requires a fresh owner"},
		{"named result root", "func f()(x int){p:=&x;*p=1;return};func main(){_=f()}", "pointer binding requires a fresh owner"},
		{"shape", "func f[T ~int](n T)T{x:=n;p:=&x;return *p};func main(){_=f(1)}", "pointer binding requires a fresh owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", pre+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

// Escape information and ownership effects are separate parts of the
// package contract. If escape analysis cannot keep the root on the stack,
// the caller must stop before producing a checked archive.
func TestLocalScalarBorrowEscapes(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nfunc Read(p *int)int{return *p}")
	must(goTool, "tool", "compile", "-p", "leaf", "-ownership", "-complete", "-pack", "-o", "leaf.a", "leaf.go")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	write(t, dir, "use.go", "package use\nimport \"leaf\"\nfunc F(n int)int{x:=n;p:=&x;return leaf.Read(p)}")
	args := []string{"tool", "compile", "-ownership", "-complete", "-p", "use", "-importcfg", "cfg"}
	must(goTool, append(args, "-o", "valid.a", "use.go")...)
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(archive, []byte("esc:")) != 1 {
		t.Fatal("expected a unique escape tag")
	}
	write(t, dir, "leaf.a", string(bytes.Replace(archive, []byte("esc:"), []byte("xxxx"), 1)))
	for _, mode := range [][]string{nil, {"-N", "-l"}} {
		flags := append([]string{}, args...)
		flags = append(flags, mode...)
		out, err := run(goTool, append(flags, "-o", "bad.a", "use.go")...)
		if err == nil || !strings.Contains(out, "local pointer borrow requires a fixed stack slot") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("heap-placed scalar: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "bad.a")); !os.IsNotExist(err) {
			t.Fatalf("unexpected rejected archive: %v", err)
		}
	}
}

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
func observe()(n int){x:=1;p:=&x;defer func(){n=*p}();defer leaf.Add(p,2);x=3;return}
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
	r:=q
	s:=r
	if *p+leaf.Read(p)!=42 || leaf.Sum(p,s)!=42 || leaf.Sum(p,&x)!=42{return false}
	y:=2
	if leaf.Update(p,&y)!=23{return false}
	*p=20
	x++
	if *q!=21{return false}
	{ x:=3;q:=&x;*q+=2;if x!=5{return false} }
	return *p==21 && branch(2)==3 && branch(-1)==0 && delayed()==7 && observe()==5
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

func TestDeferredStackBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

func report(p *int, before int) { println(before, *p) }

func scalar() {
	x := 2
	p := &x
	defer report(p, *p)
	defer leaf.Add(p, 3)
	defer report(&*p, *p)
	x = 7
}

func branch(active bool) {
	if active {
		x := 1
		p := &x
		defer report(p, *p)
		*p = 4
	}
	println("done")
}

func element(i int) {
	a := [2]int{5, 4}
	if i >= 0 && i < len(a) {
		p := &a[i]
		defer report(p, *p)
		*p += 10
	}
	a[0]++
}

func partial(stop bool) {
	var r struct{ a [2]int }
	p := &r.a[1]
	q := p
	defer func() {
		if recover() != nil { println("recover", *q) }
	}()
	defer func(){ println("last", *p) }()
	defer leaf.Add(q, 1)
	r.a[1] = 8
	if stop { panic(1) }
}
func main() {
	scalar()
	branch(false)
	branch(true)
	element(0)
	element(1)
	element(2)
	partial(false)
	partial(true)
}`)
	checkProfiles(t, dir, "2 7\n2 10\ndone\ndone\n1 4\n5 16\n4 14\nlast 9\nlast 9\nrecover 9\n")
}

func TestDeferredStackBorrowWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func show(p *int) { println(*p) }
func work(done chan int) {
	defer close(done)
	x := 2
	p := &x
	defer show(p)
	done <- 1
	*p = 4
}
func main() {
	done := make(chan int)
	go work(done)
	<-done
	<-done
}`)
	checkProfiles(t, dir, "4\n")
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
		{"\tdefer relay(p)", "main.go:7:13: ownership: local pointer borrow"},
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
		checkProfiles(t, dir, "pass\n")
	}
}

func TestLocalScalarBorrowLoops(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ version, body string }{
		{"1.21", "for i:=0;i<4;i++{p:=&i;s+=*p}"},
		{"1.22", "for i:=0;i<4;i++{p:=&i;s+=*p}"},
		{"1.22", "for i:=range 4{p:=&i;s+=*p}"},
		{"1.22", "for i:=range 4{p:=&i;q:=p;r:=q;s+=*r}"},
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
	const use = "local pointer borrow requires a dereference, a fixed local copy or a direct call argument"
	const capture = "local pointer borrow and its scalar root cannot be captured"
	for _, tc := range []struct{ name, code, want string }{
		{"exclusive root", "func main(){x:=1;p:=&x;_=write(p,&x)}", "overlapping exclusive borrows"},
		{"exclusive aliases", "func main(){x:=1;p:=&x;q:=&x;_=write(p,q)}", "overlapping exclusive borrows"},
		{"relay sibling load", "func main(){x:=1;p:=&x;use(keep(&x),*p)}", "sibling computation"},
		{"relay sibling call", "func main(){x:=1;p:=&x;use(keep(&x),read(p))}", "sibling computation"},
		{"copy overlaps", "func main(){x:=1;p:=&x;q:=p;_=write(p,q)}", "overlapping exclusive borrows"},
		{"return", "func f()*int{x:=1;p:=&x;return p};func main(){_=f()}", use},
		{"rebind overlapping another loan", "func main(){x:=1;y:=2;p:=&x;q:=&y;p=&y;_=write(p,q)}", use},
		{"address", "func main(){x:=1;p:=&x;_=**(&p)}", use},
		{"overlapping dereference", "func main(){x:=1;p:=&x;defer write(&*p,p)}", "overlapping exclusive borrows"},
		{"conversion", "func main(){x:=1;p:=&x;_=*Ref(p)}", use},
		{"relay", "func main(){x:=1;p:=&x;_=*keep(p)}", use},
		{"deferred relay", "func main(){x:=1;p:=&x;defer keep(p)}", use},
		{"deferred overlap", "func main(){x:=1;p:=&x;defer write(p,&x)}", "overlapping exclusive borrows"},
		{"deferred capture overlap", "func main(){x:=1;p:=&x;defer func(){if recover()!=nil{x++;println(*p)}}();panic(1)}", "overlapping exclusive borrows"},
		{"loop defer", "func main(){for i:=range 3{x:=i;p:=&x;defer read(p)}}", "deferred call in a loop requires scalar arguments"},
		{"goroutine", "func main(){x:=1;p:=&x;go read(p)}", use},
		{"send", "func main(){x:=1;p:=&x;c:=make(chan *int,1);c<-p}", use},
		{"compare", "func main(){x:=1;p:=&x;if p==nil{return}}", use},
		{"captured pointer", "func main(){x:=1;p:=&x;f:=func()int{return *p};_=f()}", capture},
		{"captured root", "func main(){x:=1;p:=&x;f:=func()int{return x};_=*p+f()}", capture},
		{"transitive capture", "func main(){x:=1;p:=&x;f:=func()int{return func()int{return x}()};_=*p+f()}", capture},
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
	write(t, dir, "use.go", `package use
import "leaf"
func F(n int)int{
 x:=n
 p:=&x
 return leaf.Read(p)
}
func Deferred(n int){
 x:=n
 p:=&x
 defer leaf.Read(p)
}
func Copy(n int)int{
 x:=n
 p:=&x
 q:=p
 r:=q
 return leaf.Read(r)
}
func G(n int)int{
 x:=n
 y:=1
 p:=&x
 if n<0{
  p=&y
 }
 return leaf.Read(p)
}`)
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
		if err == nil || strings.Count(out, "local pointer borrow requires a fixed stack slot") != 7 || strings.Contains(out, "internal compiler error") {
			t.Fatalf("heap-placed scalar: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "bad.a")); !os.IsNotExist(err) {
			t.Fatalf("unexpected rejected archive: %v", err)
		}
	}
}

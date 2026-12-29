// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const resultLeaf = `package leaf

func Read(p, q *int) (int, bool)   { return *p + 1, *q == 4 }
func Write(p, q *int) (int, bool)  { *p++; return *p, *q == 4 }
func Bump(p *int) (int, bool)      { *p++; return *p, true }
func Count[T ~int](x T) (T, bool)  { return x + 1, x == 2 }
func Next[T ~int](x T) (T, bool) {
	v, ok := Count(x)
	return v, ok
}
func Three(x int) (int, byte, int) { return x, 255, x + 2 }
func Add(x, y uint64) (sum, carry uint64) {
	sum = x + y
	if sum < x {
		carry = 1
	}
	return
}`

func TestScalarCallResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", resultLeaf)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

type N int

func triple(x int) (int, byte, int) { a, b, c := leaf.Three(x); return a, b, c }
func named() (x, y int)             { x, _, y = leaf.Three(3); return }
func main() {
	var a int
	var b byte
	a, b, a = triple(3)
	if a != 5 || b != 255 {
		return
	}
	_, _, _ = triple(7)
	x := 4
	p := &x
	if v, ok := leaf.Read(p, &x); !ok || v != 5 {
		return
	}
	if v, ok := leaf.Count(2); !ok || v != 3 {
		return
	}
	if v, ok := leaf.Next(N(4)); ok || v != 5 {
		return
	}
	if s, c := leaf.Add(^uint64(0), 1); s != 0 || c != 1 {
		return
	}
	if a, c := named(); a != 3 || c != 5 {
		return
	}
	_, _ = leaf.Bump(p)
 leaf.Bump(p)
 if x != 6 {
		return
	}
	func() { a, _, a = leaf.Three(a) }()
	if a != 7 {
		return
	}
	println("pass")
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestProjectedCallResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", resultLeaf+`
func Change(i *int) (int, int) { *i = 2; return 1, 88 }
func Pair(i int) (int, int) { return i+1, i+10 }
`)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

type N int
type status struct { n N; ok bool }
type record struct { field status }

func put(p *status, x *int, a []int) {
	p.n, p.ok = leaf.Count(N(2))
	*x, a[*x] = leaf.Pair(0)
}

func main() {
	defer func(){ recover() }()
	var r record
	var a [3]int
	var ns [3]N
	for i := range ns {
		ns[i], r.field.ok = leaf.Count(N(i))
		if ns[i] != N(i+1) || r.field.ok != (i == 2) { return }
	}
	a[0], _, _ = leaf.Three(3)
	if a[0] != 3 { return }

	// Save the index after Change but before the assignment to i.
	i := 0
	i, a[i] = leaf.Change(&i)
	if i != 1 || a[2] != 88 { return }

	x := 0
	put(&r.field, &x, a[:])
	if r.field.n != 3 || !r.field.ok || x != 1 || a[0] != 10 { return }
	a[0], a[0] = leaf.Pair(5)
	if a[0] != 15 { return }

	for k := 0; k < 2; k, a[k] = leaf.Pair(k) { continue }
	if a[0] != 10 || a[1] != 11 { return }
	if a[1], r.field.ok = leaf.Count(2); !r.field.ok || a[1] != 3 { return }
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestProjectedFieldIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type cursor struct { next int }
type reader struct { pos cursor }

func advance(i *int, n int) (int, int, int) {
	*i = n
	return 1, 7, 9
}
func run(n int) {
	var r reader
	var a [3]int
	p := &r.pos.next
	defer func() {
		if recover() != nil { println("panic") }
		println(r.pos.next, a[0], a[1], a[2])
	}()
	// Save both field reads after the call and before the aliased write.
	*p, a[r.pos.next], a[r.pos.next+1] = advance(p, n)
}
func main() {
	run(0)
	run(2)
	run(3)
}`)
	checkProfiles(t, dir, "1 7 9 0\npanic\n1 0 0 7\npanic\n1 0 0 0\n")
}

func TestProjectedResultOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

func at(i int) int {
	println("at")
	if i < 0 { panic(1) }
	return i
}
func values(stop bool) (int, int) {
	println("call")
	if stop { panic(2) }
	return 41, 3
}
func run(i int, stop bool) (x int) {
	defer func(){ recover() }()
	var a [2]int
	x = 7
	x, a[at(i)] = values(stop)
	return x+a[0]
}
func main() {
	println(run(-1, false))
	println(run(3, true))
	println(run(3, false))
	println(run(0, false))
}`)
	checkProfiles(t, dir, "at\n7\nat\ncall\n7\nat\ncall\n41\nat\ncall\n44\n")
}

func TestProjectedResultFailures(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type N int
type record struct{ x int }

func values[T ~int](i T) (T, bool) {
	if i == 3 { panic(1) }
	return i+4, true
}
func generic(i N) {
	a := [2]N{7, 8}
	ok := false
	defer func(){ if recover() != nil { println(a[1], ok) } }()
	a[1], ok = values(i)
	println(a[1], ok)
}
func pair() (record, int) { return record{41}, 2 }
func partial() {
	var r record
	var p *int
	defer func(){ if recover() != nil { println(r.x) } }()
	r, *p = pair()
}
func main() {
	generic(3)
	generic(0)
	partial()
}`)
	checkProfiles(t, dir, "8 false\n4 true\n41\n")
}

func TestScalarResultLookup(t *testing.T) {
	dir := setup(t)
	for _, name := range []string{"go.mod", "main.go", "leaf/leaf.go"} {
		source, err := os.ReadFile(filepath.Join("testdata", "bench", "resultlookup", name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, string(source))
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestSliceScalarResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair(s []int)([]int,int){return s,0}
func main(){
	s:=make([]int,1)
	a,n:=pair(s)
	if len(a)>0{a[0]=42}
	println(s[0],n)
}`)
	checkProfiles(t, dir, "42 0\n")
}

func TestScalarCallResultRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", resultLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"discard alias", "", "x:=3;leaf.Write(&x,&x)", "overlapping exclusive borrows"},
		{"defer", "", "defer leaf.Three(0)", "must be assigned to scalar variables"},
		{"rangeDefer", "", "for range 2 {defer leaf.Three(0)}", "must be assigned to scalar variables"},
		{"aliasBlank", "", "x:=3; _,_=leaf.Write(&x,&x)", "overlapping exclusive borrows"},
		{"overlappingStores", "func update(p,q *int){ *p,*q=1,2 }", "n:=0; update(&n,&n)", "overlapping exclusive borrows"},
		{"projected alias", "", "x:=3;var a [1]int;a[0],_=leaf.Write(&x,&x)", "overlapping exclusive borrows"},
		{"field index alias", "type cursor struct{ i int }", "var r cursor; var a [1]int; a[r.i],_=leaf.Write(&r.i,&r.i)", "overlapping exclusive borrows"},
		{"projected writes", "func update(p,q []int){p[0],_,q[0]=leaf.Three(1)}", "s:=[]int{0};update(s,s)", "overlapping exclusive borrows"},
		{"field writes", "type cell struct{n int;ok bool};func update(p,q *cell){p.n,q.ok=leaf.Count(2)}", "var x cell;update(&x,&x)", "overlapping exclusive borrows"},
		{"map destination", "", "m:=make(map[int]int);m[0],_,_=leaf.Three(0)", "unsupported multiple-result destination"},
		{"string sibling", `func pair()(int,string){return 7,"x"}`, "var a [1]int;var s string;a[0],s=pair();println(s)", "unsupported multiple-result destination"},
		{"argument", "func use(a int,b byte,c int){}", "use(leaf.Three(0))", "assigned before use"},
		{"spawn", "", "go leaf.Three(0)", "worker"},
		{"immediate", "", "_,_=func()(int,bool){return 1,true}()", "multiple results require"},
		{"closure", "", "f:=func()(int,bool){return 1,true};p:=&f;_,_=(*p)()", "multiple results require"},
		{"interface", "type I interface{ Pair()(int,bool) }; type N int; func(n N) Pair()(int,bool){return int(n),true}", "var i I=N(1);\n_,_=i.Pair()", "main.go:5:4: ownership: multiple results require a direct function call"},
		{"method owner", "type N int;func(n N) Pair()(*int,bool){return new(int),true}", "_,_=N(1).Pair()", "unsupported function declaration"},
		{"pointer", "func pair()(*int,bool){return new(int),true}", "", "returning scalars"},
		{"slice", "func pair(s []int)([]int,int){return s,0}", "s:=make([]int,1);a,_:=pair(s);c:=make(chan []int,1);c<-a", "invalid use of returned slice view"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.decl+"\nfunc main(){_,_,_=leaf.Three(0);"+tc.body+"}")
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestScalarResultSummary(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nfunc Pair(v int)(int,bool){return v,v>0}")
	write(t, dir, "client.go", "package client\nimport \"leaf\"\nfunc Run()int{v,_:=leaf.Pair(3);return v}")
	write(t, dir, "importcfg", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-p", "leaf", "-complete", "-ownership", "-o", "leaf.a", "leaf.go")
	archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	proof := []byte(summaryPrefix + "\x01\x00\x00")
	if bytes.Count(archive, proof) != 1 {
		t.Fatal("missing unique multiple-result proof")
	}
	for _, tag := range []byte{1, 4, 5, 6, 8, 10} {
		want := "result kind does not match signature"
		switch tag {
		case 5, 10:
			// The view source or effects byte consumes the only bitmap byte.
			want = "invalid bitmap length"
		case 4:
			// The next byte is a zero length in a prefix contract.
			want = "invalid minimum slice length"
		}
		mutated := bytes.Clone(proof)
		mutated[6] = tag
		write(t, dir, "leaf.a", string(bytes.Replace(archive, proof, mutated, 1)))
		out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "client", "-importcfg", "importcfg", "-o", "client.o", "client.go")
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("tag %d: %v\n%s", tag, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "client.o")); !os.IsNotExist(err) {
			t.Fatalf("tag %d produced an object: %v", tag, err)
		}
	}
}

func TestParallelResultsAndHints(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", resultLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inc(p *int) int { *p++;return *p }
func page() []byte {return make([]byte,1,4097)}
func scalar() *int {return new(int)}
func forwarded() (int,byte,int) {
	s:=page()
	p:=scalar()
	*p=len(s)
	return leaf.Three(*p)
}
func order() (int,int) {
	x:=3
	return x,inc(&x)
}
func swap() (int,int) {
	s:=page()
	x,y:=len(s),cap(s)
	x,y=y,x
	return x,inc(&y)
}
func delayed()(a int, b byte, c int) {
	defer inc(&a)
	return leaf.Three(4)
}
func main() {
	a,b,c:=forwarded()
	if a!=1 || b!=255 || c!=3{return}
	a,b,c=delayed()
	if a!=5 || b!=255 || c!=6{return}
	x,y:=order()
	if x!=4 || y!=4{return}
	x,y=swap()
	if x!=4097 || y!=2{return}
	i:=0
	s:=page()
	m:=make(map[int]int,inc(&i))
	p:=make(map[bool]int,inc(&i))
	q:=make(map[bool]int,2)
	m[i]=len(s)
	p[true]=m[2]
	q[false]=p[true]
	if i==2 && q[false]==1 {println("pass")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, got)
		}
	}
}

func TestParallelScalarStores(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page() *[12289]byte { return new([12289]byte) }
func buf() []byte { return make([]byte, 15, 8193) }
func swap(p, q *byte){ *p,*q=*q,*p }
func main(){
	for i:= range 500 {
		p:=page()
		b:=buf()
		if len(p)!=12289 || cap(p)!=12289 || cap(b)!=8193 ||len(b)!=15 { return }
		if p[44]!=0 || b[13]!=0 { return }
		p[44],b[13]=byte(i),byte(2*i)
		b[13],p[44]=p[44],b[13]
		if b[13]!=byte(i)||p[44]!=byte(2*i) { return }
		p[44],p[44]=1,2
		if p[44]!=2 { return }
	}
	var a [2]byte
	a[0],a[1]=1,2
	swap(&a[0], &a[1])
	if a[0]==2 && a[1]==1 { println("pass") }
}`)
	for _, flags := range [][]string{nil, {"-ownership", "-gcflags=-d=ssa/check/on"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, got)
		}
	}
}

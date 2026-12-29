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

func TestFreshPointerFactorySize(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	// Even an unreachable return must not cause the writer to publish a
	// fresh allocation certificate that its own reader would reject.
	for _, typ := range []string{"struct{}", "[1<<48 + 1]byte"} {
		write(t, dir, "leaf.go", fmt.Sprintf("package leaf\nfunc F() *%s { for {} }", typ))
		must(goTool, "tool", "compile", "-complete", "-p", "leaf", "-o", "ordinary.a", "leaf.go")
		msg, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "leaf", "-o", "checked.a", "leaf.go")
		if err == nil || !strings.Contains(msg, "invalid allocation size for a fresh pointer result") || !strings.Contains(msg, "leaf.go:2:") {
			t.Fatalf("fresh result %s: %v, %s", typ, err, msg)
		}
		if _, err := os.Stat(filepath.Join(dir, "checked.a")); !os.IsNotExist(err) {
			t.Fatalf("invalid pointer factory emitted an archive: %v", err)
		}
	}
	write(t, dir, "leaf/leaf.go", "package leaf\ntype Unit struct{}\nfunc Id(p *Unit)*Unit{return p}\nfunc Read(p *Unit)int{return 7}")
	write(t, dir, "leaf.go", "package main\nimport \"example.org/check/leaf\"\nfunc run()int{p:=new(leaf.Unit);return leaf.Read(leaf.Id(p))}\nfunc main(){if run()==7{println(\"ok\")}}")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v, %s", flags, err, out)
		}
	}
}

const mixedLeaf = fixedLeaf + `
type Cell struct { A int64; B int8 }
const PageSize = 12289
type Page [PageSize]byte
func NewCell() *Cell {return new(Cell)}
func NewPage() *Page {return new(Page)}
func NewInt() *int {return new(int)}
func Bump(p *int) { *p++ }
func Id(p *int) *int {return p}
func Read(p *int) int {return *p}
func Clone(v *int) *int {p:=new(int); *p=*v; return p}
type Words []Word
func Count(w Words) int {return len(w)}
`

func TestMixedAllocationResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Number()*int{return leaf.NewInt()}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
import "example.org/check/mid"
func first(k int) int {
	s:=leaf.New();if k<0{return -1}
	p:=mid.Number();*p=7
	for i,v:=range s {if k==99{return i};*p+=int(v)}
	leaf.Bump(p);return len(s)+*leaf.Id(p)
}
func second(k int)int {
	c:=leaf.NewCell();s:=leaf.New();q:=leaf.NewInt();t:=leaf.Spare()
	c.A=int64(len(s));c.B=1
	if k==0{return int(c.B)}
	*q=int(leaf.Sum(s))+cap(t);return leaf.Read(leaf.Id(q))+int(c.A)
}
// A named conversion borrows the same array, even with a separate
// pointer allocation in the frame. It must not create a third owner.
func named(stop bool) int {
	p := leaf.NewInt()
	s := leaf.New()
	v := leaf.Words(s)
	*p = leaf.Count(v)
	if stop {
		return *p
	}
	v[0] = 13
	return *p + int(s[0])
}
func local() *int {return new(int)}
func withArgument(n int)*int{p:=new(int);*p=n;return p}
func stackMap(n int)int{m:=make(map[bool]int);m[true]=n;p:=withArgument(n+1);s:=leaf.New();return m[true]+*p+len(s)}
func normal(k int){p:=local();s:=leaf.New();if k==0{return};*p=len(s)}
func stack(n int)int {r:=new(int);*r=n;q:=leaf.Id(r);s:=leaf.New();p:=local();*p=len(s);return *q+*p}
func main(){normal(0);normal(1);if first(-1)==-1 && first(99)==0 && first(1)==15 && second(0)==1 && second(1)==8200 && named(true)==7 && named(false)==20 && stack(3)==10 && stackMap(2)==12{println("pass")}}`)
	for _, flags := range [][]string{nil, {"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-N -l", "-gcflags=-N -l -m=2"}} {
		msg, err := build(t, dir, flags...)
		if err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if len(flags) > 0 {
			for _, want := range []string{
				"verified 2 fixed allocations in first on 3 exits",
				"verified 4 fixed allocations in second on 2 exits",
				"verified 2 fixed allocations in normal on 2 exits",
				"verified 2 fixed allocations in named on 2 exits",
				"verified allocation of 16 bytes for c",
			} {
				if !strings.Contains(msg, want) {
					t.Errorf("missing %q\n%s", want, msg)
				}
			}
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("%v: %v, %q", flags, err, out)
		}
	}
}

func TestMixedAllocationRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"moveBefore", "", "p:=leaf.NewInt();q:=p;s:=leaf.New();_=len(s)+*q+*p", "expected a live owner"},
		{"moveAfter", "", "s:=leaf.New();p:=leaf.NewInt();q:=p;_=len(s)+*q+*p", "expected a live owner"},
		{"relayBefore", "", "p:=leaf.NewInt();q:=leaf.Id(p);s:=leaf.New();_=len(s)+*q+*p", "expected a live owner"},
		{"relayAfter", "", "s:=leaf.New();p:=leaf.NewInt();q:=leaf.Id(p);_=len(s)+*q+*p", "expected a live owner"},
		{"selfRelay", "", "p:=leaf.NewInt();p=leaf.Id(p);s:=leaf.New();_=len(s)+*p", "cannot transfer"},
		{"crossDepth", "", "p:=leaf.NewInt();if n>0{q:=p;_=*q};s:=leaf.New();_=len(s)", "cannot transfer"},
		{"pointerFormal", "", "p:=leaf.NewInt();q:=leaf.Clone(p);s:=leaf.New();_=len(s)+*q", "fresh factory"},
		{"generic", "func number[T ~int]() *T{return new(T)}", "s:=leaf.New();p:=number[int]();_=len(s)+*p", "fresh factory"},
		{"namedSliceAddress", "", "p:=leaf.NewInt();s:=leaf.New();v:=leaf.Words(s);q:=&v;*p=leaf.Count(*q)", "must be borrowed immediately"},
		{"namedSliceRebind", "", "p:=leaf.NewInt();s:=leaf.New();v:=leaf.Words(s);v=leaf.Words(s);*p=leaf.Count(v)", "cannot prove the slice view ends"},
		{"projectedSlice", "", "p:=leaf.NewPage();s:=leaf.New();v:=p[:];_=len(v)+len(s)", "must be borrowed immediately"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.decl+"\nfunc use(n int){"+tc.body+"}\nfunc main(){use(1)}")
			if msg, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, msg)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				msg, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(msg, "main.go:") || !strings.Contains(msg, tc.want) || strings.Contains(msg, "frame audit:") || strings.Contains(msg, "internal compiler error") {
					t.Fatalf("%v: want source error %q, got %v\n%s", flags, tc.want, err, msg)
				}
			}
		})
	}
}

func TestMixedAllocationArchives(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile example/leaf=leaf.a\npackagefile example/mid=mid.a\n")
	compile := func(pkg, file, out string) {
		must(goTool, "tool", "compile", "-ownership", "-complete", "-pack", "-p", pkg, "-importcfg", "cfg", "-o", out, file)
	}
	leaf := func(size int) {
		write(t, dir, "leaf.go", fmt.Sprintf("package leaf\ntype Cell [%d]byte\nfunc New()*Cell{return new(Cell)}\n", size))
		compile("example/leaf", "leaf.go", "leaf.a")
	}
	leaf(8203)
	write(t, dir, "mid.go", "package mid\nimport \"example/leaf\"\nfunc New()*leaf.Cell{return leaf.New()}")
	compile("example/mid", "mid.go", "mid.a")
	write(t, dir, "main.go", "package main\nimport \"example/mid\"\nfunc buf()[]byte{return make([]byte,0,4101)}\nfunc main(){p:=mid.New();s:=buf();p[8202]=7;if int(p[8202])+cap(s)==4108{println(\"pass\")}}")
	compile("main", "main.go", "main.a")
	must(goTool, "tool", "link", "-importcfg", "cfg", "-o", "app", "main.a")
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("matching archives: %v, %s", err, out)
	}
	archive, err := os.ReadFile(filepath.Join(dir, "mid.a"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(summaryPrefix + "\x00\x01")
	if bytes.Count(archive, want) != 1 {
		t.Fatal("missing unique fresh pointer summary")
	}
	for _, tc := range []struct{ wire, msg string }{
		{summaryPrefix + "\x00\x00", "result kind does not match signature"},
		{summaryPrefix + "\x00\x03", "invalid slice view bounds"},
		{summaryPrefix + "\x00\x06", "result kind does not match signature"},
		{summaryPrefix + "\x00\x0b", "invalid record field"},
		{summaryPrefix + "\x00\x0c", "invalid append writer width"},
		{summaryPrefix + "\x00\x0d", "missing slice argument"},
		{summaryPrefix + "\x00\x0e", "invalid view source"},
		{summaryPrefix + "\x00\x0f", "invalid view source"},
		{summaryPrefix + "\x00\x10", "result kind does not match signature"},
		{summaryPrefix + "\x00\x13", "missing slice argument"},
		{summaryPrefix + "\x00\x14", "invalid integer parameter interval"},
		{summaryPrefix + "\x00\x15", "invalid length product parameters"},
		{summaryPrefix + "\x00\x16", "invalid view source"},
		{summaryPrefix + "\x00\x17", "invalid view source"},
		{summaryPrefix + "\x00\x18", "invalid field result offset"},
		{summaryPrefix + "\x00\x19", "result kind does not match signature"},
		{summaryPrefix + "\x00\x1a", "result kind does not match signature"},
		{summaryPrefix + "\x00\x1b", "missing slice argument"},
		{summaryPrefix + "\x00\x1c", "result kind does not match signature"},
		{summaryPrefix + string([]byte{0, wireElementResult}), "result kind does not match signature"},
		{summaryPrefix + string([]byte{0, wireBoundedStringResult}), "invalid string byte limit"},
		{summaryPrefix + string([]byte{0, wireTextErrorResult}), "invalid error result effects"},
		{summaryPrefix + string([]byte{0, wireFirstFormal}), "invalid result ordinal"},
		{"GoOB\x02\x00\x01", "missing ownership summary"},
	} {
		bad := bytes.Replace(archive, want, []byte(tc.wire), 1)
		refreshExportFingerprint(t, bad)
		write(t, dir, "mid.a", string(bad))
		out, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "main", "-importcfg", "cfg", "-o", "invalid.a", "main.go")
		if err == nil || !strings.Contains(out, tc.msg) || strings.Contains(out, "fingerprint mismatch") {
			t.Fatalf("record %x: %v, %s", tc.wire, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "invalid.a")); !os.IsNotExist(err) {
			t.Fatalf("invalid archive produced output: %v", err)
		}
	}
	write(t, dir, "mid.a", string(archive))
	leaf(16399)
	if out, err := run(goTool, "tool", "link", "-importcfg", "cfg", "-o", "stale", "main.a"); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("stale pointee size: %v, %s", err, out)
	}
}

func TestOwnershipScopes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", mixedLeaf)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

func lookup(k int) (int, bool) {
	m := make(map[bool]int)
	m[true] = k
	s := leaf.New()
	m[true]++
	x, ok := m[true]
	delete(m, true)
	m[false] = x
	clear(m)
	return x + len(s) + m[false], ok
}
func mixed(k int) (int, bool) {
	p := leaf.NewInt()
	m := make(map[bool]int)
	m[true] = k
	s := leaf.New()
	q := p
	r := leaf.Id(q)
	*r = len(s)
	m[true]++
	x, ok := m[true]
	delete(m, true)
	m[false] = x
	clear(m)
	return x + *r + m[false], ok
}
func loop(stop int) (int, bool) {
	n := 0
	for i := range 4 {
		s := leaf.New()
		p := leaf.NewInt()
		*p = i + len(s)
		if i == stop { return *p, true }
		if i == 0 { continue }
		if t := leaf.Spare(); cap(t) > 0 {
			if i == 3 { break }
			q := p2()
			n += *q + *p
		}
	}
	return n, false
}
func p2() *int { p := new(int); *p=2; return p }
func nested(flag bool) int {
	if flag {s:=leaf.New();return len(s)}
	if s:=leaf.Spare(); len(s)==0 {return cap(s)}
	return 0
}
func swap() (a, b int) {
	a = 1
	b = 2
	defer set(&b)
	return b, a
}
func set(p *int) { *p = 9 }
func pair() (int,bool) {p:=p2();return *p,true}
func containers(limit int) (int, bool) {
	m := make(map[int]int)
	var a []int
	s := leaf.New()
	p := p2()
	var b []int
	for i:=range limit {
		m[i]=i
		a=append(a, i)
		b=append(b, i)
		t:=leaf.Spare()
		if i==1 {continue}
		if cap(t) != 8193 {return -1,false}
	}
	v, ok := m[limit-1]
	clear(m)
	return v + len(a) + len(b) + len(s) + *p + len(m), ok
}
func perIteration(limit int) int {
	s:=leaf.New()
	total:=0
	for i:=range limit {
		m:=make(map[int]int)
		var x []int
		for j:=range 100 {m[j]=j; x=append(x,j)}
		t:=leaf.New()
		if i==0 {continue}
		if i==2 {break}
		total+=len(t)+len(x)+len(m)
	}
	return total+len(s)
}
type Number int
type Adder interface { Add(int) int }
func (n Number) Add(k int) int { return int(n)+k }
func count(n int) []byte {return make([]byte,2,4)}
func note(n int){if n!=7{println("bad")}}
func composite(n int) int {
	s:=leaf.New()
	p:=leaf.NewPage()
	defer note(len(s))
	t:=count(n)
	var a Adder=Number(n)
	v:=a.Add(len(t))
	f:=func(x int) int{return x+v}
	return f(leaf.Count(s)+int(leaf.Sum(s[:0]))+len(p[:]))
}
func generic[T ~int](n T) T {
	s:=leaf.New()
	m:=make(map[T]T)
	m[n]=T(len(s))
	return m[n]+n
}
func channel() int {
	s := leaf.New()
	ch := make(chan int, 1)
	ch <- len(s)
	x := <-ch
	close(ch)
	return x
}
func main() {
	if x,ok:=lookup(2); x!=10 || !ok { return }
	if x,ok:=mixed(3); x!=11 || !ok { return }
	if x,ok:=loop(1); x!=8 || !ok { return }
	if x,ok:=loop(5); x!=21 || ok { return }
	if x,y:=swap(); x!=2 || y!=9 { return }
	if x,ok:=pair(); x!=2 || !ok { return }
	if x, ok:=containers(100);x!=308 || !ok {return}
	if x, ok:=containers(0);x!=9 || ok {return}
	if perIteration(4)!=214 {return}
	if generic(3)!=10 || composite(4)!=leaf.PageSize+13{return}
	if nested(true)==7 && nested(false)==8193 && channel()==7 { println("ok") }
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

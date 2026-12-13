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
type Page [4097]byte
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
func local() *int {return new(int)}
func withArgument(n int)*int{p:=new(int);*p=n;return p}
func stackMap(n int)int{m:=make(map[bool]int);m[true]=n;p:=withArgument(n+1);s:=leaf.New();return m[true]+*p+len(s)}
func normal(k int){p:=local();s:=leaf.New();if k==0{return};*p=len(s)}
func stack(n int)int {r:=new(int);*r=n;q:=leaf.Id(r);s:=leaf.New();p:=local();*p=len(s);return *q+*p}
func main(){normal(0);normal(1);if first(-1)==-1 && first(99)==0 && first(1)==15 && second(0)==1 && second(1)==8200 && stack(3)==10 && stackMap(2)==12{println("pass")}}`)
	for _, flags := range [][]string{nil, {"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-N -l", "-gcflags=-N -l -m=2"}} {
		msg, err := build(t, dir, flags...)
		if err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		if len(flags) > 0 {
			for _, want := range []string{"verified 2 fixed allocations in first on 3 exits", "verified 4 fixed allocations in second on 2 exits", "verified 2 fixed allocations in normal on 2 exits", "verified allocation of 16 bytes for c"} {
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
		{"moveBefore", "", "p:=leaf.NewInt();q:=p;s:=leaf.New();_=len(s)+*q", "cannot transfer"},
		{"moveAfter", "", "s:=leaf.New();p:=leaf.NewInt();q:=p;_=len(s)+*q", "cannot transfer"},
		{"relayBefore", "", "p:=leaf.NewInt();q:=leaf.Id(p);s:=leaf.New();_=len(s)+*q", "cannot transfer"},
		{"relayAfter", "", "s:=leaf.New();p:=leaf.NewInt();q:=leaf.Id(p);_=len(s)+*q", "cannot transfer"},
		{"selfRelay", "", "p:=leaf.NewInt();p=leaf.Id(p);s:=leaf.New();_=len(s)+*p", "cannot transfer"},
		{"nested", "", "s:=leaf.New();if len(s)>2{p:=leaf.NewInt();_=*p}", "top-level fresh factory"},
		{"crossDepth", "", "p:=leaf.NewInt();if n>0{q:=p;_=*q};s:=leaf.New();_=len(s)", "cannot transfer"},
		{"pointerFormal", "", "p:=leaf.NewInt();q:=leaf.Clone(p);s:=leaf.New();_=len(s)+*q", "top-level fresh factory"},
		{"generic", "func number[T ~int]() *T{return new(T)}", "s:=leaf.New();p:=number[int]();_=len(s)+*p", "top-level fresh factory"},
		{"namedSlice", "", "p:=leaf.NewInt();s:=leaf.New();*p=leaf.Count(s)", "unsupported use of a fixed allocation owner"},
		{"projectedSlice", "", "p:=leaf.NewPage();s:=leaf.New();_=len(p[:])+len(s)", "unsupported use of a fixed allocation owner"},
		{"mapBefore", "", "m:=make(map[int]int);s:=leaf.New();_=len(s)+len(m)", "cannot own a map"},
		{"mapAfter", "", "s:=leaf.New();m:=make(map[int]int);_=len(s)+len(m)", "cannot own a map"},
		{"growthBefore", "", "var a []int; a=append(a,3);s:=leaf.New();_=len(s)+len(a)", "cannot own a growing slice"},
		{"growthAfter", "", "s:=leaf.New();var a []int;a=append(a,3);_=len(s)+len(a)", "cannot own a growing slice"},
		{"tuple", "func f()(int,int){p:=leaf.NewInt();s:=leaf.New();return *p,len(s)}", "_,_=f()", "multiple-result return"},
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
	want := []byte("GoOB\x03\x00\x01")
	if bytes.Count(archive, want) != 1 {
		t.Fatal("missing unique fresh pointer summary")
	}
	for _, tc := range []struct{ wire, msg string }{
		{"GoOB\x03\x00\x00", "result kind does not match signature"},
		{"GoOB\x03\x00\x03", "invalid result ordinal"},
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

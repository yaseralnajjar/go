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

const fixedLeaf = `package leaf

type Word uint16
func New() []Word { return make([]Word, 7, 8201) }
func Spare() []byte { return make([]byte, 0, 8193) }
func Sum(s []Word) Word {
	var n Word
	for _, v := range s { n += v }
	return n
}
`

const fixedMain = `package main
import "example.org/check/leaf"

func work(stage int) int {
	if stage < 0 { return -1 }
	s := leaf.New()
	if len(s) != 7 || cap(s) != 8201 || leaf.Sum(s) != 0 { return 9 }
	if stage == 0 { return 0 }
	t := leaf.Spare()
	if len(t) != 0 || cap(t) != 8193 || t == nil { return 9 }
	return stage
}
func main() {
	if work(-1) == -1 && work(0) == 0 && work(1) == 1 { println("pass") }
}
`

func TestFixedSliceResults(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	write(t, dir, "main.go", fixedMain)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if msg, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, msg)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v, %q", flags, err, out)
		}
	}
}

func TestFixedSliceRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/factory.go", fixedLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"bare", "", "leaf.New()", "defining local assignment"},
		{"deferred", "", "defer leaf.New()", "defining local assignment"},
		{"blank", "", "_=leaf.New()", "expected a scalar"},
		{"readTemporary", "", "_=len(leaf.New())", "expected a borrow"},
		{"forward", "func F()[]leaf.Word{return leaf.New()}", "", "cannot return a slice borrow"},
		{"borrow", "func F(s []byte)[]byte{return s}", "", "cannot return a slice borrow"},
		{"shortCap", "func F()[]byte{s:=make([]byte,6);return s[:1:1]}", "", "cannot return a slice borrow"},
		{"namedSlice", "type S []byte;func F()S{return make(S,1)}", "", "cannot return a slice borrow"},
		{"namedResult", "func F()(s []byte){return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"parameter", "func F(n int)[]byte{return make([]byte,1)}", "", "cannot return a slice borrow"},
		{"zero", "func F()[]byte{return make([]byte,0)}", "", "cannot return a slice borrow"},
		{"tooLarge", "func F()[]uint64{return make([]uint64,1<<46)}", "", "cannot return a slice borrow"},
		{"element", "func F()[]struct{}{return make([]struct{},2)}", "", "cannot return a slice borrow"},
		{"deferInHost", "func note(){}", "s:=leaf.New();defer note();_=len(s)", "top-level local"},
		{"nested", "", "if true { x:=leaf.New();_=len(x) }", "top-level local"},
		{"loop", "", "for range 2 { x:=leaf.New();_=len(x) }", "top-level local"},
		{"rebind", "", "s:=leaf.New();s=leaf.New();_=len(s)", "top-level local"},
		{"append", "", "s:=leaf.New();s=append(s,1);_=len(s)", "cannot grow"},
		{"copyHeader", "", "s:=leaf.New();t:=s;_=len(t)", "fresh constant-size"},
		{"mutateHeader", "func reset(p *[]leaf.Word){ *p=nil }", "s:=leaf.New();reset(&s)", "ownership:"},
		{"closure", "", "s:=leaf.New();func(){_=len(s)}()", "top-level local"},
		{"global", "var s=leaf.New()", "_=len(s)", "package variables"},
		{"worker", "func worker(ch chan int){s:=leaf.New();ch<-len(s)}", "c:=make(chan int);go worker(c);_= <-c", "top-level local"},
		{"genericFactory", "func F[T ~int]()[]T{return make([]T,2)}", "s:=F[int]();_=len(s)", "slice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nvar _ = leaf.New\n"+tc.decl+"\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: want %q, got %v\n%s", flags, tc.want, err, out)
				}
			}
		})
	}
}

func TestFixedSliceSummary(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	write(t, dir, "leaf.go", "package leaf\nfunc F()[]uint16{return make([]uint16,1,9)}")
	write(t, dir, "caller.go", "package caller\nimport \"leaf\"\nfunc F()int{s:=leaf.F();return cap(s)}")
	write(t, dir, "importcfg", "packagefile leaf=leaf.a\n")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-p", "leaf", "-o", "leaf.a", "leaf.go")
	obj, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("GoOB\x03\x00\x02\x09\x02")
	if bytes.Count(obj, want) != 1 {
		t.Fatal("missing unique fixed slice summary")
	}
	args := []string{"tool", "compile", "-complete", "-ownership", "-p", "caller", "-importcfg", "importcfg", "-o", "caller.o", "caller.go"}
	must(goTool, args...)
	if err := os.Remove(filepath.Join(dir, "caller.o")); err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(want)
	changed[len(changed)-2] = 8
	write(t, dir, "leaf.a", string(bytes.Replace(obj, want, changed, 1)))
	if msg, err := run(goTool, args...); err == nil || !strings.Contains(msg, "export data fingerprint mismatch") {
		t.Fatalf("changed allocation size: %v, %s", err, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, "caller.o")); !os.IsNotExist(err) {
		t.Fatalf("changed capacity produced an object: %v", err)
	}
	for _, bad := range [][]byte{
		[]byte("GoOB\x02\x00\x02\x09\x02"), []byte("GoOB\x03\x00\x01\x09\x02"),
		[]byte("GoOB\x03\x00\x02\x00\x02"), []byte("GoOB\x03\x00\x02\x09\x01"),
		[]byte("GoOB\x03\x00\x02\x09\x00"), []byte("GoOB\x03\x00\x02\x89\x00"),
	} {
		write(t, dir, "leaf.a", string(bytes.Replace(obj, want, bad, 1)))
		if msg, err := run(goTool, args...); err == nil || strings.Contains(msg, "internal compiler error") {
			t.Fatalf("%x: %v, %s", bad, err, msg)
		}
		if _, err := os.Stat(filepath.Join(dir, "caller.o")); !os.IsNotExist(err) {
			t.Fatalf("%x produced an object: %v", bad, err)
		}
	}
}

func TestFixedSliceReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func factory() []byte {return make([]byte,64)}
func dirty(s []byte){for i:=range s{s[i]=37}}
func use() bool {
	s:=factory()
	total:=0
	for _,v:=range s {total+=int(v)}
	dirty(s)
	return total==0
}
func main(){for range 10000 {if !use(){return}}; println("ok")}`)
	for _, flags := range [][]string{nil, {"-ownership"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v, %q", flags, err, out)
		}
	}
}

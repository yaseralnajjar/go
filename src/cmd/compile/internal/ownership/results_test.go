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
	if x != 5 {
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

func TestScalarCallResultRejections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", resultLeaf)
	for _, tc := range []struct{ name, decl, body, want string }{
		{"discard", "", "leaf.Three(0)", "must be assigned to scalar variables"},
		{"defer", "", "defer leaf.Three(0)", "must be assigned to scalar variables"},
		{"rangeDefer", "", "for range 2 {defer leaf.Three(0)}", "must be assigned to scalar variables"},
		{"aliasBlank", "", "x:=3; _,_=leaf.Write(&x,&x)", "overlapping exclusive borrows"},
		{"projection", "", "var a [1]int; a[0],_,_=leaf.Three(0)", "scalar variable destinations"},
		{"forward", "func pair()(int, byte, int){return leaf.Three(1)}", "", "assign call results before"},
		{"argument", "func use(a int,b byte,c int){}", "use(leaf.Three(0))", "assigned before use"},
		{"deferredReturn", "func set(p *int){*p=9};func swap()(a,b int){a=1;b=2;defer set(&b);return b,a}", "", "without cleanup or defer"},
		{"ownerReturn", "func makeInt()*int{return new(int)};func pair()(int,bool){p:=makeInt();*p=7;return *p,true}", "", "without cleanup or defer"},
		{"order", "func inc(p *int)int{*p++;return *p};func pair()(int,int){x:=3;return x,inc(&x)}", "", "assign call results before"},
		{"spawn", "", "go leaf.Three(0)", "worker"},
		{"immediate", "", "_,_=func()(int,bool){return 1,true}()", "multiple results require"},
		{"closure", "", "f:=func()(int,bool){return 1,true};_,_=f()", "multiple results require"},
		{"interface", "type I interface{ Pair()(int,bool) }; type N int; func(n N) Pair()(int,bool){return int(n),true}", "var i I=N(1);\n_,_=i.Pair()", "main.go:5:4: ownership: multiple results require a direct function call"},
		{"method", "type N int;func(n N) Pair()(int,bool){return int(n),true}", "_,_=N(1).Pair()", "unsupported function declaration"},
		{"pointer", "func pair()(*int,bool){return new(int),true}", "", "returning integers or booleans"},
		{"slice", "func pair(s []int)([]int,int){return s,0}", "", "returning integers or booleans"},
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
	proof := []byte("GoOB\x03\x01\x00\x00")
	if bytes.Count(archive, proof) != 1 {
		t.Fatal("missing unique multiple-result proof")
	}
	for _, tag := range []byte{1, 3} {
		mutated := bytes.Clone(proof)
		mutated[6] = tag
		write(t, dir, "leaf.a", string(bytes.Replace(archive, proof, mutated, 1)))
		out, err := run(goTool, "tool", "compile", "-complete", "-ownership", "-p", "client", "-importcfg", "importcfg", "-o", "client.o", "client.go")
		if err == nil || !strings.Contains(out, "result kind does not match signature") {
			t.Fatalf("tag %d: %v\n%s", tag, err, out)
		}
		if _, err := os.Stat(filepath.Join(dir, "client.o")); !os.IsNotExist(err) {
			t.Fatalf("tag %d produced an object: %v", tag, err)
		}
	}
}

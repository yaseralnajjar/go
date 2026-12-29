// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalScalarBorrowPlacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", scalarAccess)
	write(t, dir, "main.go", scalarBorrows)
	for _, flags := range [][]string{{"-ownership", "-gcflags=-m=2"}, {"-ownership", "-gcflags=all=-N -l -m=2"}} {
		out, err := build(t, dir, flags...)
		if err != nil || !strings.Contains(out, "verified local borrow p of x") || !strings.Contains(out, "verified local borrow s of x") {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		f, err := elf.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		syms, err := f.Symbols()
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, sym := range syms {
			switch sym.Name {
			case "runtime.ownershipAlloc", "runtime.ownershipFree", "runtime.mallocgc", "runtime.gcStart":
				t.Errorf("stack-only program contains %s", sym.Name)
			}
		}
		checkOwnershipMappingTrace(t, app, "write")
	}
}

func TestDeferredStackBorrowRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"

func inc(p *int) { *p++ }
func main() {
	page := leaf.New(4)
	x := 1
	p := &x
	defer func() {
		if recover() != nil && *p == 8 && page[0] == 4 { println("pass") }
	}()
	defer inc(p)
	x = 7
	panic(1)
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 write -1")
}

func TestDeferredProjectionRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"

type pair struct {a,b int}
func add(p,q *int){ *p+=*q }
func run(i int){
	page:=leaf.New(4)
	var x [2]pair
	j:=i&1
	p:=&x[j]
	defer func(){
		if recover()!=nil && p.a==42 && page[0]==4 { println("pass") }
	}()
	defer add(&p.a,&p.b)
	j=1-j
	x[j]=pair{1,3}
	p.a=40
	p.b=2
	panic(1)
}
func main(){run(1)}
`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 write -1")
}

func TestRangeDeferStackUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func step(p *int, i int){
	*p=*p*10+i
	if i==2 {panic(2)}
}
func main() {
	page:=leaf.New(4)
	x:=0
	p:=&x
	defer func(){if recover()!=nil && *p==3210 && page[0]==4 {println("pass")}}()
	for i:=range 6 {
		if i==4 {panic(1)}
		defer step(p,i)
	}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 write -1")
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

// Use mappings larger than the pool limit. Observe actual release order
// across package initialization, loan ends, replacement and recovery.
func TestFlowReleases(t *testing.T) {
	for _, tc := range []struct{ name, program, events string }{
		{"init", `
func init(){p:=leaf.New(1);if p[0]!=1{println("bad")}}
func main(){println("pass")}`, "1 -1 write"},
		{"loan", `
func increment(p *leaf.Page){p[0]++}
func main(){
	p:=leaf.New(1)
	q:=p
	increment(q)
	p=leaf.New(p[0])
	if p[0]==2{println("pass")}
}`, "1 2 -1 write -2"},
		{"division", `
func report(p *leaf.Page){if p[0]==1{println("pass")}}
func divide(x,y int){
	p:=leaf.New(x)
	defer report(p)
	defer func(){if recover()!=nil{}}()
	x/=y
	println("bad")
}
func main(){divide(1,0)}`, "1 write -1"},
		{"bounds", `
func report(p *leaf.Page){if p[0]==1{println("pass")}}
func main(){
	p:=leaf.New(1)
	defer report(p)
	defer func(){if recover()!=nil{}}()
	s:=make([]int,1)
	i:=2
	_=s[i]
	println("bad")
}`, "1 write -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+tc.program)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestRecordReleases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type tree struct{child *tree;data *leaf.Page}
func inc(p *leaf.Page){p[0]++}
func report(p *leaf.Page){if p[0]==2{println("pass")}}
func main(){
	p:=new(tree)
	p.child=new(tree)
	p.data=leaf.New(1)
	p.child.data=leaf.New(2)
	defer report(p.child.data)
	q:=p.data
	inc(q)
	p.data=leaf.New(p.data[0]+1)
	if p.data[0]!=3{println("bad")}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -1 write -2 -3")
}

func TestOwnerMapReleases(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	m:=make(map[int]*leaf.Page)
	m[0]=leaf.New(1)
	m[1]=leaf.New(2)
	m[0]=leaf.New(m[0][0]+2)
	delete(m,1)
	delete(m,1)
	m[1]=leaf.New(4)
	clear(m)
	m[2]=leaf.New(5)
	if m[2][0]==5 && len(m)==1{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -1 -2 4 -4 -3 5 write -5")
}

// Exercise replacement, deletion, clear, and both normal and recovered
// exits in the same frame. Each path runs enough times to exhaust the
// address-space budget if even one mapping per invocation is retained.
func TestAggregateDropBudget(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type node struct{next *node; data *leaf.Page}
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func tick(i int)(out int){
	p:=new(node)
	p.next=new(node)
	p.data=leaf.New(i)
	p.next.data=leaf.New(i+1)
	m:=make(map[int]*leaf.Page)
	m[0]=p.data
	m[1]=p.next.data
	m[0]=leaf.New(m[0][0]+m[1][0])
	delete(m,1)
	x:=m[0][0]
	clear(m)
	m[2]=leaf.New(x)
	defer func(){if recover()!=nil{out++}}()
	defer check(m[2],i+i+1)
	if i&1!=0{panic(i)}
	return m[2][0]
}
func main(){
	for i:=range 6000{
		v:=tick(i)
		if i&1==0{if v!=i+i+1{return}}else if v!=1{return}
	}
	println("pass")
}`)
	compareOutputs(t, dir, "pass\n")
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}

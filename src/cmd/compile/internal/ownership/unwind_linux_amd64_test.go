// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Each allocation gets a separate mapping. The innermost defer borrows
// the third mapping before release. Recovery runs with the first still live.
func TestUnwindLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page) { if p[0]!=3 {println("bad")} }
func raise(v int) {
	p:=leaf.New(v)
	defer check(p)
	panic(p[0])
}
func relay(v int) {
	p:=leaf.New(v)
	raise(p[0]+1)
	println("unreachable")
}
func main() {
	p:=leaf.New(1)
	defer func(){if recover()!=nil{println("pass")}}()
	relay(p[0]+1)
	println("unreachable")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -3 -2 write -1")
}

// A worker can unwind after a send. The channel transfer stays committed.
// The helper and worker must release their own pages, leaving main's page
// live until the receive completes.
func TestWorkerUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func raise(n int){
	p:=leaf.New(n)
	panic(p[0])
}
func worker(c chan<- *leaf.Page) {
	p:=leaf.New(1)
	defer func(){if recover()!=nil{println("pass")}}()
	q:=leaf.New(2)
	c<-q
	raise(p[0]+2)
	println("bad")
}
func main(){
	c:=make(chan *leaf.Page)
	go worker(c)
	v:=<-c
	if v[0]!=2{println("bad")}
}`)
	checkUnwindTrace(t, dir, "A B 1 2 3 -3 write -1 -B -2 -A")
}

func TestUnwindMovedOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func fail(n int){if n==3{panic(n)}}
func relay(){
	p:=leaf.New(1)
	if p[0]==1{
		q:=p
		r:=leaf.New(2)
		fail(q[0]+r[0])
	}
	println("bad")
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	relay()
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 -2 -1 write")
}

func checkUnwindTrace(t *testing.T, dir, events string) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), events)
	}
}

// Recovery in main can bypass either a private receive or a rendezvous
// with a parked worker. The queue or the worker must still drop the page.
func TestUnwindBeforeReceive(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"private", "c:=make(chan *leaf.Page,1);p:=leaf.New(1);c<-p", "1 write -1"},
		{"worker", "c:=make(chan *leaf.Page);go echo(c);p:=leaf.New(1);c<-p", "A 1 B write -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func echo(c chan *leaf.Page){p:=<-c;c<-p}
func fail(){panic(1)}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	`+tc.body+`
	fail()
	q:=<-c
	if q[0]==1{println("bad")}
}`)
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

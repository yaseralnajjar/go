// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// The field has no drop of its own. Keep the enclosing allocation alive
// through the last read, even when a parked worker holds the pointer.
func TestProjectedOwnerRelease(t *testing.T) {
	const helpers = `package main
import "example.org/check/leaf"
type row struct{prefix [8192]byte; items [2]leaf.Pair; count int}
//go:noinline
func makeRow(n int)*row{
	r:=new(row)
	r.items[0].A=n
	r.items[1].A=n+1
	return r
}
`
	for _, tc := range []struct {
		name, src, want string
		counts          int
	}{
		{"replace", `func main(){
 r:=makeRow(40)
 p:=&r.items[1]
 n:=p.A
 r=makeRow(1)
 if n+r.items[0].A==42{println("pass")}
}`, "1 2 -1 write -2", 2},
		{"recover", `func fail(i int){
 r:=makeRow(41)
 var p *leaf.Pair
 if i==0{p=&r.items[0]}else{p=&r.items[1]}
 if p.A==42{panic(1)}
}
func main(){defer func(){if recover()!=nil{println("pass")}}();fail(1)}`, "1 -1 write", 1},
		{"cancel", `func wait(c chan int){
 r:=makeRow(41)
 p:=&r.items[1]
 c<-p.A
 <-c
 c<-p.A
}
func main(){c:=make(chan int);go wait(c);if <-c==42{println("pass")}}`, "A B 1 write -1 -B -A", 1},
		{"loop", `func main(){
 n:=0
 for i:=range 2{
  r:=makeRow(20)
  var p *leaf.Pair
  if i==0{p=&r.items[1]}else{p=&r.items[0]}
  n+=p.A
  if i==0{continue};break
 }
 if n==41{println("pass")}
}`, "1 -1 2 -2 write", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", projectedLeaf)
			write(t, dir, "main.go", helpers+tc.src)
			compareOutputs(t, dir, "pass\n")
			const size = 8192 + 2*24 + 8
			sizes := []int{size, size}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, sizes[:tc.counts]...)
			}
		})
	}
}

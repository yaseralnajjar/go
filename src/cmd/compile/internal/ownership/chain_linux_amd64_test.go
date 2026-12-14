// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"testing"
)

func TestChainDropBudget(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func run(n int,stop bool)(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	var h *Node
	for i:=range n{h=&Node{i,h}}
	if stop{panic(1)}
	if h!=nil{return h.value==n-1}
	return false
}
func main(){for i:=range 80{if !run(131072,i%2==0){return}};println("ok")}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

// The receiver exits with the sender suspended. Its live chain owns
// exactly one page before teardown, and no slot may survive shutdown.
func TestChainWorkerRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Node struct{value int;next *Node}
func worker(c chan int){
	var h *Node
	for i:=range 100{h=&Node{i,h}}
	if h!=nil{c<-h.value}
	<-c
}
func main(){c:=make(chan int);go worker(c);if <-c==99{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 1)
	}
}

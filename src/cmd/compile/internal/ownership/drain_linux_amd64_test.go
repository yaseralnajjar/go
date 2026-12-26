// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Main is the first waiter. Close also wakes all the workers, but main
// returns before any worker can resume. Each queued receiver still owns
// its cell until its cancellation exit runs.
func TestClosedReceiverCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func cell(n int)*int{p:=new(int);*p=n;return p}
func listen(c <-chan int,i int){
	p:=cell(i)
	for v:=range c{*p+=v}
	if *p!=i{println("bad")}
}
func finish(c chan<- int){close(c)}
func main(){
	c:=make(chan int)
	for i:=range 63{go listen(c,i)}
	go finish(c)
	_,ok:=<-c
	if !ok{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 63, 0)
	}
}

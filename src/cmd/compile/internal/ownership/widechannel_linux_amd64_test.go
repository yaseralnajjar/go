// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"strings"
	"testing"
)

// Each launch uses all seven argument slots. Wake the workers in reverse
// order so that older selectors are still waiting on channels with the
// same low byte. Every returned value identifies both a worker and an arm.
func TestDisjointWorkerChannels(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Receive(a,b,c,d,e,f <-chan *int, out chan<- int, id int) {
 select {
 case p:= <-a: out<-id+*p
 case p:= <-b: out<-id+*p+1
 case p:= <-c: out<-id+*p+2
 case p:= <-d: out<-id+*p+3
 case p:= <-e: out<-id+*p+4
 case p:= <-f: out<-id+*p+5
 }
}
`)
	var src strings.Builder
	src.WriteString("package main\nimport \"example.org/check/leaf\"\nimport \"sync\"\nfunc ready(){}\nfunc main(){\nvar wg sync.WaitGroup\n")
	// Each joined group leaves one completion handle. Fill all but
	// the slots needed by the last batch of disjoint workers.
	const workers = ownershipabi.MaxWorkers
	const join = "wg.Go(ready);wg.Wait()\n"
	src.WriteString(strings.Repeat(join, ownershipabi.MaxChannels-7*workers))
	for i := range workers {
		for j := range 6 {
			fmt.Fprintf(&src, "q%d:=make(chan *int)\n", i*7+j)
		}
		fmt.Fprintf(&src, "r%d:=make(chan int,%d)\n", i, i%3)
	}
	for i := range workers {
		src.WriteString("go leaf.Receive(")
		for j := range 6 {
			fmt.Fprintf(&src, "q%d,", i*7+j)
		}
		fmt.Fprintf(&src, "r%d,%d)\n", i, 10*i)
	}
	for i := workers - 1; i >= 0; i-- {
		arm := (i + 4) % 6
		fmt.Fprintf(&src, "p%d:=new(int);*p%d=%d;q%d<-p%d\n", i, i, 1000*i, i*7+arm, i)
	}
	for i := range workers {
		fmt.Fprintf(&src, "if <-r%d!=%d{return}\n", i, 1010*i+(i+4)%6)
	}
	src.WriteString("println(\"ok\")}\n")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", strings.Replace(src.String(), join, join+join, 1))
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "too many shared channels") {
		t.Fatalf("expected rejection above shared channel limit: %v %s", err, out)
	}
}

func TestWorkerChannelLimit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(a,b,c,d,e,f,g,h chan int){}
func main(){
 a:=make(chan int)
 b:=make(chan int)
 c:=make(chan int)
 d:=make(chan int)
 e:=make(chan int)
 f:=make(chan int)
 g:=make(chan int)
 h:=make(chan int)
 go worker(a,b,c,d,e,f,g,h)
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected rejection of an unrepresentable parameter count: %v %s", err, out)
	}
}

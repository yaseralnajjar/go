// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestChannelPipeline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stage/stage.go", `package stage
func Step(in <-chan int, out chan<- int, add int){
	for range 1025 { x:=<-in;out<-x+add }
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/stage"
func main(){
	a:=make(chan int)
	b:=make(chan int,1)
	c:=make(chan int,3)
	d:=make(chan int,256)
	go stage.Step(a,b,1)
	go stage.Step(b,c,2)
	go stage.Step(c,d,4)
	for i:=range 1025 {
		a<-i
		v,ok:=<-d
		if !ok || v!=i+7 {return}
	}
	if cap(a)==0 && cap(b)==1 && cap(c)==3 && cap(d)==256 && len(d)==0 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelPipelineRepeated(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(a <-chan int,b chan<- int,id int){
	v:=<-a
	b<-v+id
}
func main(){
	a:=make(chan int,3)
	b:=make(chan int,32)
	for i:=range 32 {go worker(a,b,i)}
	for i:=range 32 {a<-i}
	total:=0
	for range 32 {v:=<-b;total+=v}
	if total==992 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelPipelineIndependent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan int){c<-1}
func wait(a,b chan int,ready chan bool){
	a<-41
	ready<-true
	b<-42
}
func main(){
	a:=make(chan int,1)
	b:=make(chan int)
	ready:=make(chan bool)
	go wait(a,b,ready)
	<-ready
	select{case b<-99:println("bad");default:}
	select{case x:=<-a:if x!=41{return};default:return}
	y:=<-b
	d:=make(chan int,1)
	go send(d)
	z:=<-d
	if y==42&&z==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Two consumers share one input. The fifth channel has no inline
// queue. Either consumer can take the first of the two values.
func TestChannelPipelineFive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func both(a,b chan int){v:=<-a;b<-v}
func main(){
 a:=make(chan int)
 b:=make(chan int)
 c:=make(chan int)
 d:=make(chan int)
 e:=make(chan int,1)
 go both(a,b)
 go both(c,d)
 go both(a,e)
 a<-5
 a<-8
 c<-42
 x:= <-b
 y:= <-d
 z:= <-e
 if x+z==13&&x!=z&&y==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelPipelineLateArgument(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func late(a chan int,v int,b chan int){b<-v}
func main(){
	a:=make(chan int)
	b:=make(chan int)
	go late(a,1,b)
	if <-b==1 && len(a)==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// The worker sees the channel identities at launch. Rebinding the
// caller's variables must not redirect a send already handed to it.
func TestChannelPipelineBindings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func both(a, b chan int) { v := <-a; b <- v }
func main() {
	a := make(chan int)
	b := make(chan int)
	out := b
	go both(a, out)
	b = a
	b <- 42
	if <-out == 42 { println("ok") }
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelPipelineReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"duplicate", "go both(a,a)"},
		{"alias", "x:=a;go both(a,x)"},
		{"reassign", "b=a;go both(a,b)"},
		{"close alias", "x:=b;go both(a,x);close(b)"},
		{"late argument", "go late(a,1,a)"},
		{"close", "go both(a,b);close(b)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := "package main\nfunc both(a,b chan int){v:=<-a;b<-v}\n"
			if tc.name == "late argument" {
				source += "func late(a chan int,v int,b chan int){b<-v}\n"
			}
			source += "func main(){a:=make(chan int);b:=make(chan int);_=len(b);" + tc.code + "}"
			write(t, dir, "main.go", source)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary control: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestChannelPipelineDrain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func source(out chan<- int){
	for i:=range 257 {out<-i}
	close(out)
}
func step(in <-chan int,out chan<- int, delta int){
	for v:=range in {out<-v+delta}
	close(out)
}
func main(){
	a:=make(chan int,3)
	b:=make(chan int)
	c:=make(chan int,1)
	d:=make(chan int,256)
	go source(a)
	go step(a,b,1)
	go step(b,c,2)
	go step(c,d,4)
	n:=0
	for v:=range d {
		if v!=n+7{return}
		n++
	}
	if n==257 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelPipelineCloseProof(t *testing.T) {
	const src = `package main
func source(out chan<- int){out<-7;close(out)}
func relay(in <-chan int,out chan<- int){for v:=range in{out<-v};close(out)}
func send(out chan<- int){out<-3}
func main(){
	a:=make(chan int,1)
	b:=make(chan int,1)
	c:=make(chan int,1)
	go source(a)
	go relay(a,b)
`
	for _, tail := range []string{
		"go relay(b,c);go send(c)",
		"go relay(b,c);go send(b)",
		"go relay(b,c);c<-1",
		"go relay(b,c);close(b)",
		"for range 2{go relay(b,c)}",
		"go relay(b,c);go relay(a,c)",
		"go relay(b,c);select{case b<-2:default:}",
	} {
		t.Run(tail, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+tail+";for range c{}}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection of conflicting close: %v %s", err, out)
			}
		})
	}
}

func TestChannelPipelineMixedDirection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func step(in <-chan int,out chan<- int){
	for v:=range in{out<-v+2}
	close(out)
}
func read(in <-chan int,ack chan<- bool){
	n:=0
	for v:=range in{n+=v}
	ack<-n==42
	close(ack)
}
func main(){
	a:=make(chan int)
	b:=make(chan int,1)
	c:=make(chan bool)
	go step(a,b)
	go read(b,c)
	a<-40
	close(a)
	ok:=<-c
	_,more:=<-c
	if ok&&!more {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectPointer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item struct{v int}
func worker(a,b,reply chan *item){
	select{
	case p:= <-a:
		p.v++
		select{case reply<-p:case reply<-p:}
	case q:= <-b:
		q.v++
		reply<-q
	}
}
func main(){
	a:=make(chan *item)
	b:=make(chan *item)
	reply:=make(chan *item)
	go worker(a,b,reply)
	p:=new(item)
	p.v=41
	select{case a<-p:case b<-p:}
	select{
	case r:= <-reply: if r.v==42 {println("ok")}
	case r:= <-reply: if r.v==42 {println("ok")}
	}
}`)
	checkProfiles(t, dir, "ok\n")
}

// The scalar comma-ok lowering rewrites the assignment in place.
// Check the original communication in either position relative to a
// pointer receive, including when the scalar arm wins.
func TestSelectMixedStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(a chan *int,b chan int){
	b<-7
	p:=new(int)
	*p=35
	a<-p
}
func main(){
	a:=make(chan *int)
	b:=make(chan int)
	go produce(a,b)
	sum:=0
	select{
	case v,ok:=<-b: if !ok{return};sum+=v
	case p:=<-a:sum+=*p
	}
	select{
	case q:=<-a:sum+=*q
	case w,ready:=<-b:if !ready{return};sum+=w
	}
	if sum==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

// The worker wakes main, then blocks before main resumes. A transfer
// by main is already committed when shutdown cancels the woken worker.
// Its arm must update the drop slot without entering the user body.
func TestSelectPointerCancellation(t *testing.T) {
	for _, tc := range []struct{ name, worker, main, events string }{
		{"receiver", `select{case p:= <-a: _=p[0];case q:= <-b:_=q[0]}`, `p:=new(batch.Batch);a<-p`, "A B 1 write -1 -B -A"},
		{"sender", `p:=new(Batch);select{case a<-p:case b<-p:}`, `q:= <-a;_=q[0]`, "A B 1 write -1 -B -A"},
		{"second sender", `p:=new(Batch);q:=new(Batch);select{case a<-p:case b<-q:}`, `v:= <-b;_=v[0]`, "A B 1 2 write -2 -1 -B -A"},
		{"first sender", `p:=new(Batch);q:=new(Batch);select{case a<-p:case b<-q:}`, `v:= <-a;_=v[0]`, "A B 1 2 write -1 -2 -B -A"},
		{"unclaimed", `p:=new(Batch);q:=new(Batch);select{case a<-p:case b<-q:}`, "", "A B 1 2 write -2 -1 -B -A"},
		{"scalar wins", `p:=new(Batch);select{case a<-p:case ack<-1:}`, `<-ack`, "A B 1 write -1 -B -A"},
		{"pointer wins", `p:=new(Batch);select{case ack<-1:case a<-p:}`, `q:= <-a;_=q[0]`, "A B 1 write -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "batch/batch.go", batchFactory+`func Worker(a,b chan *Batch,ack chan int){
				ack<-0
				`+tc.worker+`
				println("resumed after shutdown")
			}`)
			write(t, dir, "main.go", `package main
import "example.org/check/batch"
func main(){
	a:=make(chan *batch.Batch)
	b:=make(chan *batch.Batch)
	ack:=make(chan int)
	go batch.Worker(a,b,ack)
	<-ack
	`+tc.main+`
	println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

func TestSelectPointerBuffered(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type item [2048]int
func send(c,d chan *item,ack chan int){
	x:=new(item)
	x[0]=1
	c<-x
	y:=new(item)
	y[0]=2
	ack<-1
	select{case c<-y: case d<-y:}
	ack<-2
}
func main(){
	c:=make(chan *item,1)
	d:=make(chan *item)
	ack:=make(chan int)
	go send(c,d,ack)
	<-ack
	select{case p:= <-c:if p[0]!=1{return};default:return}
	<-ack
	select{case q:= <-c:if q[0]!=2{return};default:return}
	p:=new(item)
	p[0]=3
	select{case d<-p:return;default:if p[0]!=3{return}}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// The only matching send uses bit 63 of the ready and offer masks.
func TestSelectPointerLastArm(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(a,b chan *int,ack chan int) {
	p:=new(int)
	*p=42
	ack<-0
	select{
	`+strings.Repeat("case a<-p:\n", 63)+`
	case b<-p:
	}
	ack<-1
}
func main(){
	a:=make(chan *int)
	b:=make(chan *int)
	ack:=make(chan int)
	go worker(a,b,ack)
	<-ack
	q:= <-b
	<-ack
	if *q==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSelectPointerReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"after send", "p:=new(int); select{case a<-p:_=*p;case b<-p:}", "expected a live owner"},
		{"after join", "p:=new(int);q:=new(int);select{case a<-p:case b<-q:};_=*q", "expected a live owner"},
		{"alias", "p:=new(int);q:=p;select{case a<-p:case b<-p:};_=*q", "ownership:"},
		{"second send", "p:=new(int);a<-p;select{case a<-p:case b<-p:}", "cannot move a borrow or a moved owner"},
		{"nil", "select{case a<-nil:case b<-nil:}", "named heap owner"},
		{"anonymous", "select{case a<-new(int):case b<-new(int):}", "named heap owner"},
		{"discard", "select{case <-a:case <-b:}", "fresh local owner"},
		{"overwrite", "p:=new(int);select{case p= <-a:case p= <-b:};_=*p", "fresh local owner"},
		{"comma ok", "select{case p,ok:= <-a:if ok{_=*p};default:}", "fresh local owner"},
		{"retained", "p:=new(int);defer observe(p);select{case a<-p:case b<-p:}", "borrowed by defer"},
		{"backedge", "p:=new(int);for range 2{select{case a<-p:case b<-p:}}", "loop backedge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func observe(p *int){_=*p}
func w(a,b chan *int){}
func main(){a:=make(chan *int);b:=make(chan *int);go w(a,b);%s}`, tc.body))
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("want %q: %v %s", tc.want, err, out)
				}
			}
		})
	}
}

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
		{"replace waiting", `p:=New(7);select{case p=<-a:case p=<-b:};println(p[0])`, "", "A B 1 write -1 -B -A"},
		{"replace first", `p:=New(7);select{case p=<-a:case p=<-b:};println(p[0])`, `q:=batch.New(9);a<-q`, "A B 1 2 write -2 -1 -B -A"},
		{"replace second", `p:=New(7);select{case p=<-a:case p=<-b:};println(p[0])`, `q:=batch.New(9);b<-q`, "A B 1 2 write -2 -1 -B -A"},
		{"replace mixed", `p:=New(7);select{case p=<-a:case <-ack:};println(p[0])`, `ack<-1`, "A B 1 write -1 -B -A"},
		{"discard matched", `select{case <-a:case _= <-b:}`, `p:=new(batch.Batch);b<-p`, "A B 1 write -1 -B -A"},
		{"discard waiting", `select{case <-a:case <-b:}`, "", "A B write -B -A"},
		{"guarded receiver", `select{case p,ok:= <-a: if ok{_=p[0]};case q,ok:= <-b:if ok{_=q[0]}}`, `p:=new(batch.Batch);b<-p`, "A B 1 write -1 -B -A"},
		{"guarded no winner", `select{case p,ok:= <-a: if ok{_=p[0]};case q,ok:= <-b:if ok{_=q[0]}}`, "", "A B write -B -A"},
		{"receiver", `select{case p:= <-a: _=p[0];case q:= <-b:_=q[0]}`, `p:=new(batch.Batch);a<-p`, "A B 1 write -1 -B -A"},
		{"sender", `p:=new(Batch);select{case a<-p:case b<-p:}`, `q:= <-a;_=q[0]`, "A B 1 write -1 -B -A"},
		{"fresh first", `select{case a<-new(Batch):case b<-new(Batch):}`, `v:= <-a;_=v[0]`, "A B 1 2 write -1 -2 -B -A"},
		{"fresh second", `select{case a<-new(Batch):case b<-new(Batch):}`, `v:= <-b;_=v[0]`, "A B 1 2 write -2 -1 -B -A"},
		{"fresh unclaimed", `select{case a<-new(Batch):case b<-new(Batch):}`, "", "A B 1 2 write -2 -1 -B -A"},
		{"fresh scalar", `select{case a<-new(Batch):case ack<-1:}`, `<-ack`, "A B 1 write -1 -B -A"},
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

// A losing receive cannot clobber the destination or retire the old
// generation. Alternate the active arm, including a default, and check
// the identity of every allocation through its value at release.
func TestSelectOwnerReplacement(t *testing.T) {
	const produce = `func produce(a,b chan *int, ack chan int){p:=cell(2);b<-p;<-ack;q:=cell(3);a<-q;<-ack}
`
	for _, tc := range []struct {
		name, worker, init, body string
		values                   []uint64
		peak                     uint64
	}{
		{"overwrite", produce, "p:=new(int)", `select{case p=<-a:case p=<-b:};ack<-1;if *p!=2{return};select{case p=<-a:case p=<-b:};ack<-1;*p+=10`, []uint64{0, 2, 13}, 2},
		{"initialize", produce, "var p *int", `select{case p=<-a:case p=<-b:};ack<-1;*p+=10;select{case p=<-a:case p=<-b:};ack<-1;*p+=20`, []uint64{12, 23}, 2},
		{"different slots", produce, "p,q:=cell(7),cell(8)", `select{case p=<-a:case q=<-b:};ack<-1;*p+=10;*q+=20;select{case p=<-a:case q=<-b:};ack<-1;*p+=30;*q+=40`, []uint64{17, 8, 62, 33}, 3},
		{"default", "func produce(a,b chan *int, ack chan int){}\n", "p:=cell(4)", `select{case p=<-a:case p=<-b:default:*p+=10};*p+=20`, []uint64{34}, 1},
		{"loop", produce, "p:=cell(7)", `for range 2{select{case p=<-a:case p=<-b:};ack<-1;*p+=10}`, []uint64{7, 12, 13}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+tc.worker+`func main(){
				a:=make(chan *int);b:=make(chan *int)
				ack:=make(chan int)
				`+tc.init+`
				go produce(a,b,ack)
				`+tc.body+`
				println("ok")
			}`)
			checkReplacementLedger(t, dir, 8, tc.values, tc.peak)
		})
	}
}

func TestSelectPointerReject(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"after send", "p:=new(int); select{case a<-p:_=*p;case b<-p:}", "expected a live owner"},
		{"after join", "p:=new(int);q:=new(int);select{case a<-p:case b<-q:};_=*q", "expected a live owner"},
		{"alias", "p:=new(int);q:=p;select{case a<-p:case b<-p:};_=*q", "ownership:"},
		{"second send", "p:=new(int);a<-p;select{case a<-p:case b<-p:}", "cannot move a borrow or a moved owner"},
		{"nil", "select{case a<-nil:case b<-nil:}", "named heap owner"},
		{"stale mixed", "p:=new(int);a<-p;select{case a<-new(int):case b<-p:}", "cannot move a borrow or a moved owner"},
		{"mixed retained", "p:=new(int);defer observe(p);select{case a<-new(int):case b<-p:}", "borrowed by defer"},
		{"mixed stale input", "p:=new(int);a<-p;select{case a<-new(*p):case b<-new(int):}", "expected a live owner"},
		{"local address", "x:=1;select{case a<-new(int):case b<-&x:}", "named heap owner"},
		{"discard stale", "p:=new(int);select{case <-a:case b<-p:_=*p}", "expected a live owner"},
		{"overwrite live loan", "p:=new(int);q:=p;*p++;select{case p= <-a:case p= <-b:};println(*p,*q)", "ownership:"},
		{"overwrite borrowed local", "x:=1;p:=&x;select{case p= <-a:default:};println(*p)", "ownership:"},
		{"overwrite missed", "p:=new(int);a<-p;select{case p= <-a:default:};println(*p)", "ownership:"},
		{"overwrite branch", "var p *int;select{case p= <-a:case <-b:};println(*p)", "ownership:"},
		{"overwrite escaped", "p:=new(int);pp:=&p;select{case p= <-a:default:};println(**pp)", "ownership:"},
		{"untested pair", "select{case p,ok:= <-a:_=ok;_=*p;default:}", "test the receive status before using either binding"},
		{"closed arm", "select{case p,ok:= <-a:if !ok{_=*p};default:}", "expected a live owner"},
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

// Selecting a closed pointer channel wins over default. A blocked
// selector may wake with a value, or with no value if close won.
func TestSelectPointerStatus(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"buffered", `
func work(c <-chan *int){}
func main(){
	c:=make(chan *int,257)
	go work(c)
	p:=new(int);*p=88;c<-p
	close(c)
	total:=0
	for range 2{
		select{
		case x,ok:=<-c:
			if ok {total+=*x} else {total++}
		default: return
		}
	}
	if total==89 {println("pass")}
}`},
		{"blocked", `
func work(c chan<- *int,d chan int){
	p:=new(int)
	*p=37
	c<-p
	close(c)
}
func main(){
	c:=make(chan *int)
	d:=make(chan int)
	go work(c,d)
	total:=0
	for range 2 {
		select {
		case x,ok:=<-c:
			if !ok {total++;continue}
			total+=*x
		case <-d: return
		}
	}
	if total==38 {println("pass")}
}`},
		{"close", `
func work(c chan<- *int,d chan int){close(c)}
func main(){
	c:=make(chan *int)
	d:=make(chan int)
	go work(c,d)
	select {
	case x,ok:=<-c:
		if ok { _=*x;return }
		println("pass")
	case <-d: return
	}
}`},
		{"worker", `
func work(c <-chan *int,d chan int){
	select{
	case x,ok:=<-c: if ok {d<-*x} else {d<-9}
	case <-d: return
	}
}
func main(){
	c:=make(chan *int)
	d:=make(chan int)
	go work(c,d)
	close(c)
	if <-d==9{println("pass")}
}`},
		{"single", `
func work(c chan<- *int){close(c)}
func main(){
	c:=make(chan *int)
	go work(c)
	select{case p,ok:=<-c:if ok{_=*p;return}}
	println("pass")
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// Close selects the receive, then main exits before the worker resumes.
// Cancellation must discard the result without creating a live owner
// or allowing either arm's user code to run.
func TestSelectPointerClosedCancellation(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
type page [2048]int
//go:noinline
func alloc()*page{return new(page)}
func wait(c <-chan *page,d chan int) {
	p:=alloc()
	d<-p[0]
	select{
	case v,ok:=<-c:
		if ok {p[0]=v[0]}
		println("resumed")
	case <-d:println("other")
	}
}
func main(){
	c:=make(chan *page)
	d:=make(chan int)
	go wait(c,d)
	<-d
	close(c)
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A B 1 write -1 -B -A", 16384)
	}
}

func TestSelectPointerUnguardedAfterPair(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func work(c chan<- *int){close(c)}
func main(){
	c:=make(chan *int)
	go work(c)
	select{
	case x,ok:=<-c:
		if ok{_=*x}
		y:=<-c
		_=*y
	default:
	}
}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove exclusive close") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("expected close rejection: %v %s", err, out)
	}
}

func TestFreshSend(t *testing.T) {
	for _, tc := range []struct{ name, worker, body string }{
		{"private", "", "a:=make(chan *int,2);a<-new(int);a<-new(42);p:=<-a;q:=<-a;if *p+*q!=42{return}"},
		{"direct", "func w(a chan *int){a<-new(42)}", "a:=make(chan *int);go w(a);p:=<-a;if *p!=42{return}"},
		{"literal", "type T struct{N int};func w(a chan *T){a<-&T{42}}", "a:=make(chan *T);go w(a);p:=<-a;if p.N!=42{return}"},
		{"parked", `func w(a,b chan *int){select{case a<-new(42):case b<-new(42):}}`, `a:=make(chan *int);b:=make(chan *int);go w(a,b);select{case p:=<-a:if *p!=42{return};case p:=<-b:if *p!=42{return}}`},
		{"main", `func w(a,b chan *int,c chan int){select{case p:=<-a:c<-*p;case p:=<-b:c<-*p}}`, `a:=make(chan *int);b:=make(chan *int);c:=make(chan int);go w(a,b,c);select{case a<-new(42):case b<-new(42):};n:=<-c;if n!=42{return}`},
		{"default", `func w(a chan *int,c chan int){n:=<-c;p:=<-a;if n+*p==42{c<-1}}`, `a:=make(chan *int);c:=make(chan int);go w(a,c);i:=0;select{case a<-new(step(&i)):return;case a<-new(step(&i)):return;default:};c<-i;a<-new(40);r:=<-c;if r!=1{return}`},
		{"mixed", `func w(a chan *int,c chan int){i:=0;select{case c<-step(&i):case a<-new(step(&i)):case c<-step(&i):};c<-i}`, `a:=make(chan *int);c:=make(chan int);go w(a,c);p:=<-a;n:=<-c;if *p!=2||n!=3{return}`},
		{"factory", `func cell(v int)*int{return new(v)};func w(a chan *int){select{case a<-cell(42):case a<-new(42):}}`, `a:=make(chan *int);go w(a);p:=<-a;if *p!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func step(p *int)int{*p++;return *p}
`+tc.worker+"\nfunc main(){"+tc.body+`;println("ok")}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

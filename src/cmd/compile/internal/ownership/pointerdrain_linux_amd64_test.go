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

func TestPointerDrain(t *testing.T) {
	for _, cap := range []int{0, 1, 7, 256} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
type message struct{id int}
func produce(c chan<- *message){
	for i:=range 513{
		p:=new(message)
		p.id=i
		c<-p
	}
	close(c)
}
func main(){
	c:=make(chan *message,%d)
	go produce(c)
	total:=0
	n:=0
	for p:=range c{
		if p.id!=n{return}
		n++
		if p.id%%2!=0 {continue}
		total+=p.id
	}
	for q:=range c{_=q.id;return}
	if n==513&&total==256*257{println("ok")}
}`, cap))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestPointerDrainWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(in <-chan *int, out chan<- int){
	n:=0
	for p:=range in{n+=*p}
	out<-n
}
func main(){
	in:=make(chan *int,4)
	out:=make(chan int)
	for range 4{go worker(in,out)}
	for i:=range 513{
		p:=new(int)
		*p=i
		in<-p
	}
	close(in)
	total:=0
	for range 4{total+= <-out}
	if total==256*513{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerDrainReject(t *testing.T) {
	for _, tc := range []struct{ name, worker, body string }{
		{"single receive", "p:= <-in;_=*p", "close(c)"},
		{"selected receive", "select{case p:= <-in:_=*p;default:}", "close(c)"},
		{"receive after range", "for p:=range in{_=*p};p:= <-in;_=*p", "close(c)"},
		{"parent receive", "", "close(c);p:= <-c;_=*p"},
		{"parent select", "", "close(c);select{case p:= <-c:_=*p;default:}"},
		{"duplicate close", "", "close(c);close(c)"},
		{"late send", "", "close(c);p:=new(int);c<-p"},
		{"overwritten owner", "p:=new(int);for p=range in{_=*p}", "close(c)"},
		{"read after discard", "for range in{};p:=<-in;_=*p", "close(c)"},
		{"read after discard in main", "", "close(c);for range c{};p:=<-c;_=*p"},
		{"use after move", "for p:=range in{out<-p;_=*p}", "close(c)"},
		{"failed receive", "p,ok:= <-in;if !ok{_=*p}", "close(c)"},
		{"after join", "p,ok:= <-in;if ok{_=*p};_=*p", "close(c)"},
		{"second test", "p,ok:= <-in;if ok{out<-p};if ok{_=*p}", "close(c)"},
		{"failure send", "p,ok:= <-in;if ok{return};out<-p", "close(c)"},
		{"delayed read", "p,ok:= <-in;println(1);_=*p;if ok{return}", "close(c)"},
		{"delayed move", "p,ok:= <-in;println(1);out<-p;if ok{return}", "close(c)"},
		{"delayed mutation", "p,ok:= <-in;println(1);ok=true;if ok{_=*p}", "close(c)"},
		{"delayed shadow", "p,ok:= <-in;{ok:=true;if ok{_=*p}};if ok{return}", "close(c)"},
		{"status capture", "p,ok:= <-in;f:=func(){ok=true};f();if ok{_=*p}", "close(c)"},
		{"owner capture", "p,ok:= <-in;f:=func(){_=*p};f();if ok{return}", "close(c)"},
		{"unrelated guard", "p,ok:= <-in;q,ready:= <-in;if ready{_=*p};if ok{_=*q}", "close(c)"},
		{"delayed retest", "p,ok:= <-in;println(1);if ok{out<-p};println(2);if ok{_=*p}", "close(c)"},
		{"delayed failure", "p,ok:= <-in;println(1);if !ok{_=*p}", "close(c)"},
		{"changed flag", "p,ok:= <-in;ok=true;if ok{_=*p}", "close(c)"},
		{"condition initializer", "p,ok:= <-in;if ok=true;ok{_=*p}", "close(c)"},
		{"inverted", "p,ok:= <-in;if ok{_=*p}else{_=*p}", "close(c)"},
		{"read before status", "p,ok:= <-in;if *p>0 && ok{return}", "close(c)"},
		{"failed conjunction", "p,ok:= <-in;if !ok && *p==0{return}", "close(c)"},
		{"failed disjunction", "p,ok:= <-in;if ok || *p==0{return}", "close(c)"},
		{"negated failure", "p,ok:= <-in;if !(!ok && *p==0){return}", "close(c)"},
		{"nested tail", "p,ok:= <-in;if !(ok && *p==0) && *p!=1{return}", "close(c)"},
		{"negated moved", "p,ok:= <-in;if !(ok && *p==0){out<-p}", "close(c)"},
		{"status comparison", "p,ok:= <-in;if ok==false && *p==0{return}", "close(c)"},
		{"wrong comparison", "p,ok:= <-in;if false!=ok || *p==0{return}", "close(c)"},
		{"unguarded tail", "p,ok:= <-in;if ok && *p>0 || *p<0{return}", "close(c)"},
		{"failure on join", "p,ok:= <-in;if ok && *p==0{return};_=*p", "close(c)"},
		{"failure in arm", "p,ok:= <-in;if !ok || *p==0{out<-p}", "close(c)"},
		{"move in guard arm", "p,ok:= <-in;if ok && *p==0{out<-p;_=*p}", "close(c)"},
		{"second compound test", "p,ok:= <-in;if ok && *p==0{out<-p};if ok && *p==0{return}", "close(c)"},
		{"mutated guard", "p,ok:= <-in;ok=true;if ok && *p==0{return}", "close(c)"},
		{"receive twice", "p,ok:= <-in;if !ok{return};q:= <-in;_=*q+*p", "close(c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(in <-chan *int,out chan<- *int){`+tc.worker+`}
func main(){
	c:=make(chan *int)
	d:=make(chan *int)
	go worker(c,d)
	`+tc.body+`
}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

// The closed channel can hold more messages after a break. The frame
// drops the current element and shutdown drops the unconsumed tail.
func TestPointerDrainRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"discard", "<-c;_= <-c;<-c;<-c;println(\"pass\")", "A B 1 2 3 -B -1 -2 -3 write -A"},
		{"discard before break", "for range c{println(\"pass\");break}", "A B 1 2 3 -B -1 write -2 -3 -A"},
		{"discard before select body", "select{case <-c:println(\"pass\");default:return}", "A B 1 2 3 -B -1 write -2 -3 -A"},
		{"complete", "for p:=range c{if p[0]==1 {continue}};println(\"pass\")", "A B 1 2 3 -B -1 -2 -3 write -A"},
		{"partial", "for p:=range c{if p[0]==1 {break}};println(\"pass\")", "A B 1 2 3 -B -1 write -2 -3 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type block [2048]int
func send(c chan<- *block,ack chan int){
	for i:=range 3{
		p:=new(block)
		p[0]=i+1
		c<-p
	}
	ack<-1
	close(c)
}
func main(){
	c:=make(chan *block,3)
	ack:=make(chan int)
	go send(c,ack)
	<-ack
	`+tc.body+`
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

// A loop-local receive may move to the next stage. No frame may
// release that message on the loop backedge after it has moved.
func TestPointerDrainForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type batch [128]int
func create(c chan<- *batch){
	for i:=range 16384{
		p:=new(batch)
		p[127]=i
		c<-p
	}
	close(c)
}
func next(c <-chan *batch,d chan<- *batch){
	for p:=range c{
		p[127]++
		d<-p
	}
	close(d)
}
func main(){
	c:=make(chan *batch,5)
	d:=make(chan *batch,3)
	go create(c)
	go next(c,d)
	n:=0
	for x:=range d{
		n++
		if x[127]!=n{return}
	}
	if n==16384{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerReceiveStatus(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- *int){
	for i:=range 2{
		p:=new(int)
		*p=i+1
		c<-p
	}
	close(c)
}
func main(){
	c:=make(chan *int,1)
	go send(c)
	if x,ok:= <-c; ok {if *x!=1{return}}else{return}
	y,got:= <-c
	if !got{return}
	if *y!=2{return}
	if z,more:= <-c;more{_=*z;return}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// A closed receive must skip every remaining test. A non-nil result
// still belongs to the receiver when a later test fails.
func TestPointerReceiveCondition(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"delayed", "p,ok:= <-c;v:=10;if ok{*p+=v}else{return}"},
		{"delayed negated", "p,ok:= <-c;v:=10;if !ok||!positive(p){return};*p+=v"},
		{"select delayed", "select{case p,ok:= <-c:v:=10;if ok{*p+=v}else{return};case <-other:return}"},
		{"shadow", "p,ok:= <-c;v:=10;{ok:=true;if !ok{return}};if ok{*p+=v}else{return}"},
		{"and", "p,ok:= <-c;if ok && *p>0 && positive(p){*p+=10}else{return}"},
		{"or", "p,ok:= <-c;if !ok || *p<0 || !positive(p){return};*p+=10"},
		{"negate chain", "p,ok:= <-c;if !(ok && *p>0){return};*p+=10"},
		{"double negate", "p,ok:= <-c;if !!ok && *p>0{*p+=10}else{return}"},
		{"inverted or", "p,ok:= <-c;if !(!ok || *p<1) && positive(p){*p+=10}else{return}"},
		{"mixed left", "p,ok:= <-c;if !(ok && *p>0) || !positive(p){return};*p+=10"},
		{"explicit false", "p,ok:= <-c;if ok==false || *p<1{return};*p+=10"},
		{"explicit true", "p,ok:= <-c;if true==ok && positive(p){*p+=10}else{return}"},
		{"select negated", "select{case p,ok:= <-c:if !(ok && positive(p)){return};*p+=10;case <-other:return}"},
		{"nested", "p,ok:= <-c;if ok && (*p<0 || positive(p)){*p+=10}else{return}"},
		{"if init", "if p,ok:= <-c; !ok || !positive(p){return}else{*p+=10}"},
		{"select", "select{case p,ok:= <-c:if ok && positive(p){*p+=10}else{return};case <-other:return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func positive(p *int)bool{return *p>0}
func send(c chan<- *int,other chan<- int){
 a:=new(1)
 b:=new(2)
 c<-a
 c<-b
 close(c)
}
func main(){
 c:=make(chan *int,2)
 other:=make(chan int)
 go send(c,other)
 `+tc.body+`
 x,more:= <-c
 if more && *x==0{return}
 y,again:= <-c
 if !(!again || !positive(y)){return}
 z,last:= <-c
 if !last || positive(z){println("ok")}
}`)
			checkReplacementLedger(t, dir, 8, []uint64{11, 2}, 2)
		})
	}
}

// Worker blocks with a live unrelated cell. Main returns before the
// worker can resume, including after a match or a close notification.
func TestPointerDrainCancellation(t *testing.T) {
	for _, receive := range []struct{ name, body string }{
		{"discard", `<-c;_=*keep`},
		{"discard range", `for range c{*keep++}`},
		{"range", `for p:=range c{*keep+=*p}`},
		{"status", `p,ok:= <-c;if ok{*keep+=*p}`},
		{"guard", `p,ok:= <-c;if ok && *p==0{*keep+=*p}`},
	} {
		for _, finish := range []struct {
			name, body string
			cells      int
		}{
			{"waiting", "", 1},
			{"matched", "p:=new(int);c<-p", 2},
			{"closed", "close(c)", 1},
			{"delivered then closed", "p:=new(int);c<-p;close(c)", 2},
		} {
			t.Run(receive.name+"/"+finish.name, func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", `package main
//go:noinline
func cell(v int)*int{p:=new(int);*p=v;return p}
func consume(c <-chan *int, ready chan<- int){
	keep:=cell(1)
	ready<-1
	`+receive.body+`
	println("resumed")
}
func main(){
	c:=make(chan *int)
	ready:=make(chan int)
	go consume(c,ready)
	<-ready
	`+finish.body+`
	println("pass")
}`)
				for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
					if out, err := build(t, dir, flags...); err != nil {
						t.Fatalf("%v: %v %s", flags, err, out)
					}
					checkWorkerPools(t, filepath.Join(dir, "app"), finish.cells, 0)
				}
			})
		}
	}
}

// Both pointers have conditional cleanup from their respective
// receive sites. Test in reverse order and cross a second receive
// before the first value is available to user code.
func TestPointerReceivePending(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"two", `p,ok:= <-c;q,ready:= <-c;if !ready{return};*q+=20;if !ok{return};*p+=10`},
		{"closed", `p,ok:= <-c;q,ready:= <-c;r,last:= <-c;if last{_=*r;return};if !ready{return};*q+=20;if !ok{return};*p+=10`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
func send(c chan<- *int){a:=new(1);b:=new(2);c<-a;c<-b;close(c)}
func main(){
 c:=make(chan *int,2)
 go send(c)
 `+tc.body+`
 println("ok")
}`)
			checkReplacementLedger(t, d, 8, []uint64{11, 22}, 2)
		})
	}
}

// A return between receipt and the status test must drop exactly the
// delivered values. Receiving from a drained channel adds no owner.
func TestPointerReceiveEarlyExit(t *testing.T) {
	for _, body := range []string{
		"p,ok:= <-c;if done(){println(\"ok\");return};if ok{*p=9}",
		"p,ok:= <-c;q,more:= <-c;if done(){println(\"ok\");return};if more{*q=4};if ok{*p=9}",
	} {
		d := setup(t)
		write(t, d, "main.go", `package main
//go:noinline
func done()bool{return true}
func send(c chan<- *int){p:=new(7);c<-p;close(c)}
func main(){
 c:=make(chan *int,1)
 go send(c)
 `+body+`
}`)
		checkReplacementLedger(t, d, 8, []uint64{7}, 1)
	}
}

// The rendezvous tells main that the worker has finished its receive.
// Keep the worker blocked until process exit, before it tests the status.
func TestPointerReceivePendingCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, send string
		cells      int
	}{
		{"delivered", "p:=new(7);c<-p", 1},
		{"closed", "close(c)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", `package main
func consume(c <-chan *int,ready chan<- int,stop <-chan int){
 p,ok:= <-c
 ready<-1
 <-stop
 if ok{println(*p)}
}
func main(){
 c:=make(chan *int)
 ready:=make(chan int)
 stop:=make(chan int)
 go consume(c,ready,stop)
 `+tc.send+`
 <-ready
 println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, d, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(d, "app"), tc.cells, 0)
			}
		})
	}
}

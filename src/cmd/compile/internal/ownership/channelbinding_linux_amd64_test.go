// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"os"
	"testing"
)

func TestChannelBindings(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"alias", `func main(){c:=make(chan int,1);d:=c;close(d);_,ok:=<-c;println(ok)}`, "false"},
		{"replace", `func main(){c:=make(chan int,1);c=make(chan int,2);close(c);println(cap(c))}`, "2"},
		{"parallel", `func main(){
	a:=make(chan int,1)
	b:=make(chan int,1)
	a<-7
	b<-9
	a,b=b,a
	x:=<-a
	y:=<-b
	println(x,y)
}`, "9 7"},
		{"join", `func choose()bool{return true}
func main(){
	a:=make(chan int,1)
	var b chan int
	if choose(){b=a}else{c:=a;b=c}
	d:=a
	for range 4 { b,d=d,b }
	a<-7
	println(<-b)
}`, "7"},
		{"distinct arguments", `func send(a,b chan int){a<-7;b<-9}
func main(){
	c:=make(chan int)
	old:=c
	c=make(chan int)
	go send(old,c)
	x:=<-old
	y:=<-c
	println(x,y)
}`, "7 9"},
		{"capture", `func push(c chan int){c<-9}
func main(){
	c:=make(chan int)
	d:=c
	go func(){d<-7}()
	c=make(chan int)
	go push(c)
	x:=<-d
	y:=<-c
	println(x,y)
}`, "7 9"},
		{"helper", `func send(c chan int){c<-42}
func read(c chan int,done chan int){done<- <-c}
func main(){
	c:=make(chan int,1)
	d:=make(chan int,1)
	done:=make(chan int)
	go read(c,done)
	go read(d,done)
	c<-7
	x:=<-done
	c=d
	send(c)
	y:=<-done
	println(x,y)
}`, "7 42"},
		{"tree completion", `func leaf(out,done chan int){out<-1;done<-1}
func root(out,done chan int){
	for range 3 {go leaf(out,done)}
	other:=done
	other<-1
}
func main(){
	out:=make(chan int,4)
	done:=make(chan int,8)
	go root(out,done)
	for range 4{<-done}
	close(out)
	n:=0
	for i:=range out {n+=i}
	println(n)
}`, "3"},
		{"slice send", `func take(in <-chan []byte,done chan int){
	n:=0
	for s:=range in {n+=len(s)}
	done<-n
}
func main(){
	in:=make(chan []byte,1)
	done:=make(chan int)
	go take(in,done)
	s:=make([]byte,2,4)
	ch:=in
	ch<-s
	close(in)
	println(<-done)
}`, "2"},
		{"slice receive", `func produce(out chan<- []byte){s:=make([]byte,2,4);s[1]=42;out<-s}
func main(){
	in:=make(chan []byte,4)
	go produce(in)
	b:=in
	s:=<-b
	println(s[1])
}`, "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestChannelBindingPacket(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", packetLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func consume(c <-chan *leaf.Item,done chan int){
	n:=0
	for p:=range c {n+=p.Seq}
	done<-n
}
func main(){
	in:=make(chan *leaf.Item,2)
	done:=make(chan int)
	go consume(in,done)
	p:=leaf.New()
	p.Seq=42
	other:=in
	in<-p
	close(other)
	println(<-done)
}`)
	checkProfiles(t, dir, "42\n")
}

func TestChannelBindingReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"ambiguous", "var x chan int;if flag(){x=a}else{x=b};close(x)"},
		{"backedge", "x:=a;for range 2 {close(x);x=b}"},
		{"loop before replacement", "x:=a;for range 2 {if flag(){continue};x=b};close(x)"},
		{"pointer", "p:=&a;old:=a;*p=b;close(old);close(a)"},
		{"closure store", "old:=a;func(){old=b}();close(old)"},
		{"mutable capture", "go func(){a<-1}();a=b;println(<-a)"},
		{"two closers", "old:=a;close(old);close(a)"},
		{"stale", "old:=a;close(a);a=make(chan int,1);old<-1"},
		{"parallel duplicate", "x,y:=a,b;x,y=y,y;close(x);close(y)"},
		{"hidden sender", "old:=a;go func(){close(a)}();old<-42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func flag()bool{return true}
func main(){a:=make(chan int,1);b:=make(chan int,1);_=cap(b);`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestChannelBindingLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	c:=make(chan *int,1)
	old:=c
	p:=new(7)
	c<-p
	close(c)
	c=make(chan *int,1)
	q:=new(9)
	c<-q
	x:=<-old
	y:=<-c
	println(*x,*y)
}`)
	checkChannelPayloads(t, dir, "7 9\n")
}

// The previous queue has no remaining source name after replacement.
// The queued owner still needs exactly one drop, independently of the
// payload received from the new queue.
func TestChannelGenerationLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type queue struct { ch chan *int }
func (q *queue) reset() {
	close(q.ch)
	q.ch = make(chan *int,1)
}
func main(){
	q:=&queue{ch:make(chan *int,1)}
	p:=new(7)
	q.ch<-p
	q.reset()
	r:=new(9)
	q.ch<-r
	x:=<-q.ch
	println(*x)
}`)
	checkChannelPayloads(t, dir, "9\n")
}

func checkChannelPayloads(t *testing.T, dir, want string) {
	t.Helper()
	checkProfiles(t, dir, want)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		values := make(map[uint64]int)
		stats, err := readLedger(pipe, want, func(g generation, v uint64) {
			if g.size != 8 {
				t.Errorf("unexpected generation %+v", g)
			}
			values[v]++
		})
		if err != nil || stats.acquired != 2 || stats.released != 2 || stats.peakBytes != 16 || values[7] != 1 || values[9] != 1 {
			return fmt.Errorf("ledger %+v values %v: %v", stats, values, err)
		}
		return nil
	})
}

func TestChannelBindingBroadcast(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/bench/broadcast/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	checkProfiles(t, dir, "ok\n")
}

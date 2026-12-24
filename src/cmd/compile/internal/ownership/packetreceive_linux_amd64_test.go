// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPacketReceive(t *testing.T) {
	const use = `p.Data=append(p.Data,3,4,5);out<-p.Seq+int(p.Data[0])+int(p.Data[4])`
	for _, tc := range []struct{ name, body, send string }{
		{"initial view", "p:= <-in;b:=p.Data;p.Data=append(p.Data,3,4,5);p.Data=append(p.Data,6);p.Data[0]=8;out<-p.Seq+int(b[0])+int(p.Data[4])", "in<-p"},
		{"single", "p:= <-in;" + use, "in<-p"},
		{"selected", "select{case p:= <-in:" + use + ";case p:= <-in:" + use + "}", "in<-p"},
		{"guarded", "p,ok:= <-in;if ok{" + use + "}", "in<-p;close(in)"},
		{"closed", "first,present:= <-in;if present{_=first.Seq};p,ok:= <-in;if ok{" + use + "}else{out<-42}", "in<-p;close(in)"},
		{"early return", "p,ok:= <-in;if !ok{out<-1;return};" + use, "in<-p;close(in)"},
		{"selected pair", "select{case p,ok:= <-in:if ok{" + use + "};case p,ok:= <-in:if ok{" + use + "}}", "in<-p;close(in)"},
		{"selected closed", "first,present:= <-in;if present{_=first.Seq};select{case p,ok:= <-in:if !ok{out<-42;return};" + use + ";default:out<-1}", "in<-p;close(in)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", packetLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in <-chan *leaf.Item,out chan<- int){`+tc.body+`}
func main(){
 in:=make(chan *leaf.Item,1)
 out:=make(chan int)
 p:=leaf.New()
 p.Seq=36
 p.Data[0]=1
 `+tc.send+`
 go worker(in,out)
 if <-out==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPacketReceiveReject(t *testing.T) {
	for _, tc := range []struct{ name, body, end string }{
		{"possibly closed", "p:= <-in;_=p.Seq", "close(in)"},
		{"possibly closed select", "select{case p:= <-in:_=p.Data[0];default:}", "close(in)"},
		{"untested", "p,ok:= <-in;_=ok;_=p.Data[0]", "close(in)"},
		{"failed", "p,ok:= <-in;if ok{_=p.Seq}else{_=p.Data[0]}", "close(in)"},
		{"after guard", "p,ok:= <-in;if ok{_=p.Seq};_=p.Data[0]", "close(in)"},
		{"failed selected", "select{case p,ok:= <-in:if ok{_=p.Seq}else{_=p.Data[0]};default:}", "close(in)"},
		{"second receive", "p,ok:= <-in;if ok{_=p.Seq};q:= <-in;_=q.Data[0]", "close(in)"},
		{"second selected", "select{case p,ok:= <-in:if ok{_=p.Seq};q:= <-in;_=q.Data[0];default:}", "close(in)"},
		{"changed status", "p,ok:= <-in;ok=true;if ok{_=p.Data[0]}", "close(in)"},
		{"wrong status", "p,ok:= <-in;other:=ok;if other{_=p.Data[0]}", "close(in)"},
		{"guard fallthrough", "p,ok:= <-in;if !ok{println(1)};_=p.Data[0]", "close(in)"},
		{"existing", "var p *leaf.Item;select{case p= <-in:_=p.Seq;default:}", ""},
		{"alias after guard", "p,ok:= <-in;q:=p;if ok{_=p.Seq};_=q.Data[0]", "close(in)"},
		{"grown view", "p:= <-in;p.Data=append(p.Data,1,2,3);b:=p.Data;p.Data=append(p.Data,4);_=b[0]", ""},
		{"capture", "p:= <-in;f:=func(){_=p.Data[0]};f()", ""},
		{"retained", "var s []byte;select{case p:= <-in:s=p.Data;default:};_=len(s)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", packetLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in <-chan *leaf.Item){`+tc.body+`}
func main(){
 in:=make(chan *leaf.Item,1)
 go worker(in)
 p:=leaf.New()
 in<-p
 `+tc.end+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

// A closed receive must not form the array address. A live receive
// must drop any later allocation before dropping the enclosing packet.
func TestPacketSelectedRelease(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		// Stable pointer copies denote the same packet. A write and a
		// header replacement through either name must be visible through
		// the other, with one retirement per allocation.
		{"copy", `p:= <-in;q:=p;q.Data=append(q.Data,2);out<-q.Seq+int(p.Data[65537])`},
		{"range copy", `for p:=range in{q:=p;p.Data=append(p.Data,2);out<-p.Seq+int(q.Data[65537])}`},
		{"single", `p:= <-in;p.Data=append(p.Data,2);out<-p.Seq+int(p.Data[65537])`},
		{"pair", `p,ok:= <-in;if ok{p.Data=append(p.Data,2);out<-p.Seq+int(p.Data[65537])}`},
		{"selected", `select{case p:= <-in:p.Data=append(p.Data,2);out<-p.Seq+int(p.Data[65537]);case <-stop:}`},
		{"selected loop", `n:=0;for range 2{
 select{case p,ok:= <-in:if !ok{continue};p.Data=append(p.Data,2);n+=p.Seq+int(p.Data[65537]);case <-stop:return}
 };out<-n`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", strings.Replace(packetLeaf, "2,4", "65537", 1))
			end := ""
			if tc.name == "selected loop" || tc.name == "pair" || tc.name == "range copy" {
				end = "close(in)"
			}
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in <-chan *leaf.Item,stop <-chan int,out chan<- int){`+tc.body+`}
func main(){
 in:=make(chan *leaf.Item)
 stop:=make(chan int)
 out:=make(chan int)
 go worker(in,stop,out)
 p:=leaf.New()
 p.Seq=40
 in<-p
 `+end+`
 if <-out==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				// With an unbuffered reply the sender can still own
				// the record at shutdown. In the loop, the first iteration
				// must retire it before the closed receive and the reply.
				events := "A 1 B 2 write -2 -1 -B -A"
				if tc.name == "selected loop" {
					events = "A 1 B 2 -2 -1 -B write -A"
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), events)
			}
		})
	}
}

// The first packet is still live when evaluation of the second
// constructor fails. No partial allocation for the second may start,
// and its remaining arguments must not run.
func TestRecordInitializerUnwind(t *testing.T) {
	for _, tc := range []struct{ name, args string }{
		{"first", "bad(n)==7,later()"},
		{"second", "true,bad(n)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/packet.go", strings.Replace(initializedPacket, "2,4", "65537", 1))
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func bad(n int)int{if n==7{panic(n)};return n}
func later()int{println("too late");return 1}
func build(n int){
 p:=leaf.New(true,41)
 p.Data[0]=1
 q:=leaf.New(`+tc.args+`)
 println(p.Seq+q.Seq)
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 build(7)
 println("bad")
}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write", 65537)
			}
		})
	}
}

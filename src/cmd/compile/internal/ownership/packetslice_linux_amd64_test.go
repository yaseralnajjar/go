// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSliceTransfer(t *testing.T) {
	const use = `s=append(s,3,4,5); out<-len(s)+int(s[0])+int(s[4])`
	for _, tc := range []struct{ name, body, before, end string }{
		{"single", "s:= <-in;" + use, "s[0]=32", ""},
		{"selected", "select{case s:= <-in:" + use + ";case s:= <-in:" + use + "}", "s[0]=32", ""},
		{"guarded", "s,ok:= <-in;if ok{" + use + "}", "s[0]=32", "close(in)"},
		{"closed", "first,present:= <-in;if present{_=first[0]};s,ok:= <-in;if ok{_=len(s)}else{out<-42}", "s[0]=32", "close(in)"},
		{"early return", "s,ok:= <-in;if !ok{out<-1;return};" + use, "s[0]=32", "close(in)"},
		{"selected pair", "select{case s,ok:= <-in:if ok{" + use + "};case s,ok:= <-in:if ok{" + use + "}}", "s[0]=32", "close(in)"},
		{"selected closed", "first,present:= <-in;if present{_=first[0]};select{case s,ok:= <-in:if !ok{out<-42;return};" + use + ";default:out<-1}", "s[0]=32", "close(in)"},
		{"range", "for s:= range in{" + use + "}", "fill(s)", "close(in)"},
		{"capacity", "for s:=range in{if s!=nil&&len(s)==2&&cap(s)==4{s=append(s,8,2);out<-int(s[0])+int(s[2])+int(s[3])}}", "fill(s)", "close(in)"},
		{"unused", "for s:=range in{out<-len(s)+cap(s)+36}", "", "close(in)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fill(s []byte){s[0]=32}
func worker(in <-chan []byte,out chan<- int){`+tc.body+`}
func main(){
 in:=make(chan []byte,1)
 out:=make(chan int)
 s:=make([]byte,2,4)
 `+tc.before+`
 in<-s
 `+tc.end+`
 go worker(in,out)
 if <-out==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestSliceTransferReject(t *testing.T) {
	const input = "s:=make([]byte,2,4);"
	const take = "for s:=range in{_=len(s)}"
	for _, tc := range []struct{ name, producer, worker string }{
		{"moved read", input + "in<-s;_=s[0]", take},
		{"moved write", input + "in<-s;s[0]=1", take},
		{"moved function", input + "in<-s;fill(s)", take},
		{"moved loop", input + "for range 2{in<-s}", take},
		{"conditional", input + "if flag{in<-s};fill(s)", take},
		{"alias", input + "b:=s;in<-s;_=b[0]", take},
		{"subslice", input + "b:=s[:1];in<-s;fill(b)", take},
		{"capacity alias", input + "b:=s[2:4];in<-s;fill(b)", take},
		{"address", input + "b:=&s[0];in<-s;_=*b", take},
		{"deferred", input + "defer fill(s);in<-s", take},
		{"capture", input + "f:=func(){fill(s)};in<-s;f()", take},
		{"loan after replacement", input + "v:=s[:];s=make([]byte,2,4);in<-s;fill(v)", take},
		{"resized then reused", input + "s=append(s,1);in<-s;fill(s)", take},
		{"reuse after nil", input + "in<-s;in<-nil;in<-s", take},
		{"mixed lengths duplicate", input + "in<-s;t:=make([]byte,3,4);in<-t;in<-s", take},
		{"mixed capacities stale view", input + "in<-s;t:=make([]byte,2,5);v:=t[:];in<-t;fill(v)", take},
		{"capture receiver", input + "in<-s", "for s:=range in{f:=func(){fill(s)};f()}"},
		{"unguarded", input + "in<-s", "s:= <-in;_=len(s)"},
		{"closed", input + "in<-s", "s,ok:= <-in;if ok{_=len(s)}else{_=s[0]}"},
		{"outside guard", input + "in<-s", "s,ok:= <-in;if ok{_=len(s)};_=s[0]"},
		{"receiver escape", input + "in<-s", "var b []byte;for s:=range in{b=s};_=len(b)"},
		{"borrow across growth", input + "in<-s", "for s:=range in{s=append(s,1,2,3);b:=s;s=append(s,4);_=b[1]}"},
		{"reuse after aliased send", input + "ch:=in;ch<-s;fill(s)", take},
		{"other launch stale owner", input + "in<-s;other:=make(chan []byte);go worker(other);other<-s", take},
		{"shadow layout stale owner", input + "in<-s;other:=make(chan []byte);t:=make([]byte,3,4);other<-t;go worker(other);fill(t)", take},
		{"outside list", "if s:=make([]byte,2,4);flag{in<-s}", take},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fill(s []byte){s[0]=32}
func worker(in <-chan []byte){`+tc.worker+`}
func main(){
 in:=make(chan []byte,1)
 go worker(in)
 flag:=true;_=flag
 `+tc.producer+`
 close(in)
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestWorkerSliceTransfer(t *testing.T) {
	const use = `s=append(s,1,2);if s[0]+s[2]+s[3]==42{println("pass")}`
	for _, tc := range []struct{ name, close, receive string }{
		{"direct", "", "s:= <-in;" + use},
		{"range", "defer close(out)", "for s:= range in{" + use + "}"},
		{"pair", "defer close(out)", "s,ok:= <-in;if ok{" + use + "}"},
		{"selected", "defer close(out)", "select{case s,ok:= <-in:if ok{" + use + "};case s,ok:= <-in:if ok{" + use + "}}"},
		{"closed", "defer close(out)", "s,ok:= <-in;if !ok{return};t,more:= <-in;if more{_=t[0]}else{" + use + "}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func produce(out chan<- []byte){
	`+tc.close+`
	s:=make([]byte,2,4);s[0]=39;out<-s
}
func main(){
	in:=make(chan []byte,1)
	go produce(in)
	`+tc.receive+`
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestPacketPipeline(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", packetLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func produce(out chan<- *leaf.Item){
	defer close(out)
	for i:=range 32{
		p:=leaf.New()
		p.Seq=i
		p.Data[0]=byte(i)
		out<-p
	}
}
func transform(in <-chan *leaf.Item,out chan<- []int){
	defer close(out)
	for p:=range in{
		s:=make([]int,2,4)
		s[0]=p.Seq
		s[1]=int(p.Data[0])
		out<-s
	}
}
func main(){
	items:=make(chan *leaf.Item,2)
	values:=make(chan []int,1)
	go produce(items)
	go transform(items,values)
	n:=0
	for s:=range values{
		s=append(s,1,2,3)
		n+=s[0]+s[1]+s[4]
	}
	if n==32*34{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestWorkerPacketTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", packetLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func produce(out chan<- *leaf.Item){
	defer close(out)
	p:=leaf.New();p.Seq=40;b:=p.Data;b[0]=2;out<-p
}
func main(){
	in:=make(chan *leaf.Item,1)
	go produce(in)
	for p:=range in{
		if p.Seq+int(p.Data[0])==42{println("pass")}
	}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestWorkerSliceTransferReject(t *testing.T) {
	const send = "s:=make([]byte,2,4);out<-s;"
	const launch = "go produce(in);"
	const use = "s:= <-in;_=s[1]"
	for _, tc := range []struct{ name, body, main string }{
		{"read after send", send + "_=s[0]", launch + use},
		{"mutate after send", send + "s[1]=2", launch + use},
		{"double send", send + "out<-s", launch + use},
		{"shorter", send + "t:=make([]byte,1,4);out<-t", launch + use},
		{"nil", send + "out<-nil", launch + use},
		{"main different", send, launch + "t:=make([]byte,3,4);in<-t;" + use},
		{"second worker", send, launch + "go other(in);" + use},
		{"reversed order", send, "go other(in);" + launch + use},
		{"producer alias", send + "b:=out;b<-nil", launch + use},
		{"consumer alias", send, launch + "b:=in;close(b);s:= <-in;_=s[1]"},
		{"ordinary call", send, launch + "produce(in);" + use},
		{"consumer capture", send, launch + "s:= <-in;f:=func(){_=s[0]};f()"},
		{"early close", "defer close(out);" + send, launch + use},
		{"close and send", "close(out);" + send, launch + use},
		{"closed pair", "defer close(out);" + send, launch + "s,ok:= <-in;if !ok{_=s[1]}"},
		{"two closers", "defer close(out);" + send, launch + launch + "for s:=range in{_=len(s)}"},
		{"wrong receive", "defer close(out);" + send, launch + "s,ok:= <-in;if ok{_=s[0]};_=len(s)"},
		{"grow and send", "s:=make([]byte,2,4);s=append(s,1);out<-s", launch + use},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			extra := ""
			if strings.Contains(tc.main, "go other(") {
				extra = "func other(out chan<- []byte){t:=make([]byte,1,4);out<-t}"
			}
			write(t, dir, "main.go", `package main
func produce(out chan<- []byte){`+tc.body+`}
`+extra+`
func main(){
	in:=make(chan []byte,4)
	`+tc.main+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSliceForward(t *testing.T) {
	for _, tc := range []struct{ name, body, close, receive string }{
		{"range", "defer close(out);for s:=range in{s[0]++;out<-s}", "close(in)", "for t:=range out{if t[0]==42{println(\"pass\")}}"},
		{"select", "defer close(out);for s:=range in{s[0]++;select{case out<-s:case out<-s:}}", "close(in)", "for t:=range out{if t[0]==42{println(\"pass\")}}"},
		{"single", "s:= <-in;s[0]++;out<-s", "", "t:= <-out;if t[0]==42{println(\"pass\")}"},
		{"early exit", "defer close(out);for s:=range in{if s[0]==0{continue};s[0]++;out<-s}", "close(in)", "for t:=range out{if t[0]==42{println(\"pass\")}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func forward(in <-chan []byte,out chan<- []byte){`+tc.body+`}
func main(){
	in:=make(chan []byte,1)
	out:=make(chan []byte,1)
	go forward(in,out)
	s:=make([]byte,2,4);s[0]=41
	in<-s
	`+tc.close+`
	`+tc.receive+`
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestRecordForward(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", packetLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward(in <-chan *leaf.Item,out chan<- *leaf.Item){
	defer close(out)
	for p:=range in{
		b:=p.Data
		b[0]++
		p.Seq++
		out<-p
	}
}
func main(){
	in:=make(chan *leaf.Item,1)
	out:=make(chan *leaf.Item,1)
	go forward(in,out)
	p:=leaf.New();p.Data[0]=1;p.Seq=39
	in<-p
	close(in)
	for q:=range out{
		if q.Seq+int(q.Data[0])==42{println("pass")}
	}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"late read", "out<-s;_=s[0]"},
		{"late write", "out<-s;s[0]++"},
		{"late copy", "out<-s;clear(s)"},
		{"late borrow", "out<-s;_=len(s)"},
		{"duplicate", "out<-s;out<-s"},
		{"conditional duplicate", "if s[0]!=0{out<-s};out<-s"},
		{"selected", "select{case out<-s:case out<-s:};_=s[0]"},
		{"alias", "b:=s;out<-s;_=b[1]"},
		{"derived", "b:=s[:4];out<-s;_=b[3]"},
		{"replace before", "s=make([]byte,2,4);out<-s"},
		{"resize before", "s=append(s,1);out<-s"},
		{"resize after", "out<-s;s=append(s,1)"},
		{"slice before", "s=s[:1];out<-s"},
		{"mixed dimensions", "out<-s;t:=make([]byte,1,4);out<-t"},
		{"nested loop", "for range 2{out<-s}"},
		{"capture", "f:=func(){s[0]++};out<-s;f()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func forward(in <-chan []byte,out chan<- []byte){
	defer close(out)
	for s:=range in{`+tc.body+`}
}
func main(){
	in:=make(chan []byte,1)
	out:=make(chan []byte,1)
	go forward(in,out)
	s:=make([]byte,2,4);s[0]=41
	in<-s
	close(in)
	for t:=range out{_=t[0]}
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"late view", "b:=p.Data;out<-p;_=b[0]"},
		{"late field", "out<-p;_=p.Seq"},
		{"late header", "out<-p;_=len(p.Data)"},
		{"grow", "p.Data=append(p.Data,1);out<-p"},
		{"replace", "p.Data=make([]byte,2,4);out<-p"},
		{"second send", "out<-p;out<-p"},
		{"different origin", "out<-p;q:=leaf.Other();out<-q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", packetLeaf+`func Other()*Item{return &Item{Data:make([]byte,3,4)}}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func forward(in <-chan *leaf.Item,out chan<- *leaf.Item){
	defer close(out)
	for p:=range in{`+tc.body+`}
}
func main(){
	in:=make(chan *leaf.Item,1)
	out:=make(chan *leaf.Item,1)
	go forward(in,out)
	p:=leaf.New()
	in<-p
	close(in)
	for q:=range out{_=q.Seq}
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSliceTransferEmpty(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(out chan<- []byte){
	defer close(out)
	for range 16{
		s:=make([]byte,0,4)
		if s!=nil && len(s)==0 && cap(s)==4{out<-s}
	}
}
func main(){
	in:=make(chan []byte,2)
	go produce(in)
	n:=0
	for s:=range in{
		if s==nil||len(s)!=0||cap(s)!=4{return}
		s=append(s,42,1,2,3)
		s=append(s,9)
		if s[0]!=42||s[4]!=9{return}
		n++
	}
	if n==16{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSliceTransferSizeReject(t *testing.T) {
	for _, tc := range []struct{ name, elem, storage string }{
		{"nil", "byte", "[]byte(nil)"},
		{"dynamic", "byte", "make([]byte,size())"},
		{"nested", "[]byte", "make([][]byte,1)"},
		{"pointer", "*int", "make([]*int,1)"},
		{"string", "string", "make([]string,1)"},
		{"zero element", "struct{}", "make([]struct{},1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func size()int{return 2}
func consume(in <-chan []`+tc.elem+`){for s:=range in{_=len(s)}}
func main(){
	in:=make(chan []`+tc.elem+`,1)
	go consume(in)
	s:=`+tc.storage+`
	in<-s
	close(in)
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestGuardedForward(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"pair", "for range 2{s,ok:= <-in;if ok{s[0]++;out<-s}}"},
		{"stop", "for range 2{s,ok:= <-in;if !ok{return};s[0]++;out<-s}"},
		{"select", "for range 2{select{case s,ok:= <-in:if !ok{continue};s[0]++;out<-s;case <-stop:return}}"},
		{"competing", "for range 2{select{case s,ok:= <-in:if ok{s[0]++;out<-s};case t,ok:= <-in:if ok{t[0]++;out<-t}}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func forward(in <-chan []byte,out chan<- []byte,stop <-chan int){
	defer close(out)
	`+tc.body+`
}
func main(){
	in:=make(chan []byte,1)
	out:=make(chan []byte,1)
	stop:=make(chan int)
	go forward(in,out,stop)
	s:=make([]byte,2,4);s[0]=41
	in<-s
	close(in)
	n:=0
	for t:=range out{n+=int(t[0])}
	if n==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestGuardedForwardReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"closed read", "s,ok:= <-in;if !ok{println(s[0]);out<-s}"},
		{"false path", "s,ok:= <-in;if ok{_=s[0]}else{out<-s}"},
		{"changed status after move", "s,ok:= <-in;ok=true;if ok{out<-s;clear(s)}"},
		{"unguarded", "s,ok:= <-in;if ok{_=len(s)};out<-s"},
		{"late", "s,ok:= <-in;if ok{out<-s;_=s[0]}"},
		{"late negative", "s,ok:= <-in;if !ok{return};out<-s;s[0]++"},
		{"second", "s,ok:= <-in;if ok{out<-s;out<-s}"},
		{"selected late", "select{case s,ok:= <-in:if ok{out<-s;clear(s)};default:}"},
		{"selected closed read", "select{case s,ok:= <-in:if !ok{println(s[0]);out<-s};default:}"},
		{"reuse after selected growth", "select{case s,ok:= <-in:if ok{s=append(s,1);out<-s;clear(s)};default:}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func forward(in <-chan []byte,out chan<- []byte){
	defer close(out)
	`+tc.body+`
}
func main(){
	in:=make(chan []byte,1)
	out:=make(chan []byte,1)
	go forward(in,out)
	s:=make([]byte,2,4);s[0]=41
	in<-s
	close(in)
	for t:=range out{_=len(t)}
}`)
			rejectProfiles(t, dir)
		})
	}
}

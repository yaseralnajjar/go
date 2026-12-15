// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const recordChannel = `package main
type tag int8
type item struct{A tag; B bool; C uint16; D [2]int16}
func value(i int)item{return item{tag(-i),false,65535,[2]int16{-32768,int16(i)}}}
func send(c chan<- item){c<-value(42)}
func good(x item)bool{return x.A==-42&&!x.B&&x.C==65535&&x.D[0]==-32768&&x.D[1]==42}
`

func TestChannelWord(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"private", `c:=make(chan item,2);x:=value(42);c<-x;x.A=1;y:=<-c;if !good(y){return}`},
		{"shared", `c:=make(chan item);go send(c);x:=<-c;if !good(x){return}`},
		{"send copy", `c:=make(chan item,1);done:=make(chan bool);go func(){a:=<-c;done<-good(a)}();a:=value(42);c<-a;a.B=true;if !<-done{return}`},
		{"select", `c:=make(chan item);go send(c);select{case x:=<-c:if !good(x){return}}`},
		{"closed", `c:=make(chan item);go func(){c<-value(42);close(c)}();x,ok:=<-c;if !ok||!good(x){return};z,ok:=<-c;if ok||z!=(item{}){return}`},
		{"range", `c:=make(chan item,3);go func(){for i:=range 100{c<-value(i)};close(c)}();i:=0;for x:=range c{if x.D[1]!=int16(i){return};i++};if i!=100{return}`},
		{"array", `c:=make(chan [8]byte);go func(){c<-[8]byte{0,255,127,128,1,2,3,254}}();x:=<-c;if x!=([8]byte{0,255,127,128,1,2,3,254}){return}`},
		{"float", `c:=make(chan [2]float32);go func(){c<-[2]float32{-1.5,0.125}}();x:=<-c;if x[0]!=-1.5||x[1]!=0.125{return}`},
		{"padding", `type r struct{X byte;Y int32};c:=make(chan r);go func(){c<-r{255,-123456}}();x:=<-c;if x.X!=255||x.Y!= -123456{return}`},
		{"nested", `type pair struct{a int8;b bool};c:=make(chan [2]pair);go func(){c<-[2]pair{{-1,false},{-128,true}}}();x:=<-c;if x[0].a!= -1||x[0].b||x[1].a!= -128||!x[1].b{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWordImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Inner struct{ low byte;high uint16 }
type Entry struct{ Flags [2]bool; Data Inner }
func Send(c chan<- Entry){c<-Entry{[2]bool{true,false},Inner{7,65535}}}
func Valid(v Entry)bool{return v.Flags[0]&&!v.Flags[1]&&v.Data.low==7&&v.Data.high==65535}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){c:=make(chan leaf.Entry);go leaf.Send(c);v:=<-c;if leaf.Valid(v){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelWordReceive(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"private close", `c:=make(chan item,1);c<-value(42);close(c);x,ok:=<-c;if !ok||!good(x){return};z,ok:=<-c;if ok||z!=(item{}){return}`},
		{"private blank", `c:=make(chan item,1);c<-value(42);_,ok:=<-c;if !ok{return}`},
		{"closed select", `c:=make(chan item);go func(){close(c)}();select{case x,ok:=<-c:if ok||x!=(item{}){return}}`},
		{"send select", `c:=make(chan item);done:=make(chan bool);go func(){x:=<-c;done<-good(x)}();select{case c<-value(42):};if !<-done{return}`},
		{"assign", `c:=make(chan item);go send(c);var x item;var ok bool;x,ok=<-c;if !ok||!good(x){return}`},
		{"discard", `c:=make(chan item);go send(c);<-c`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChannelWordReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"pointer", `type T struct{P *int}`},
		{"nested pointer", `type T [1]struct{P *int}`},
		{"too large", `type T [9]byte`},
		{"trailing padding", `type T struct{A int64;B byte}`},
		{"blank", `type T struct{_ int16;B byte}`},
		{"empty array", `type T [0]int`},
		{"embedded", `type T struct{int}`},
		{"mutex", `import "sync";type T struct{M sync.Mutex}`},
		{"atomic", `import "sync/atomic";type T [1]atomic.Int32`},
		{"zero size", `type T struct{A struct{};B byte}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, body := range []string{`c:=make(chan T,1);c<-T{};<-c`, `c:=make(chan T);go func(){c<-T{}}();<-c`} {
				dir := setup(t)
				write(t, dir, "main.go", "package main\n"+tc.decl+"\nfunc main(){"+body+"}")
				rejectProfiles(t, dir)
			}
		})
	}
}

func TestChannelWordEvaluation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recordChannel+`
func next(n *int)item{*n++;return value(*n)}
func main(){
	c:=make(chan item,2)
	done:=make(chan int)
	go func(){x:=<-c;y:=<-c;done<-int(x.D[1])*10+int(y.D[1])}()
	n:=0
	c<-next(&n)
	select{case c<-next(&n):}
	v:=<-done
	if n==2&&v==12{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelWordFloat(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair struct{A,B float32}
func send(c chan pair,z float32){c<-pair{-z,z/z}}
func main(){
	c:=make(chan pair)
	go send(c,0)
	v:=<-c
	if 1/v.A<0&&v.B!=v.B{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChannelWordSelect(t *testing.T) {
	const decl = `
func idle(a,b chan item){}
func mixed(a chan item,b chan *int){}
func next(n *int)item{*n++;return value(*n)}
`
	for _, tc := range []struct{ name, body string }{
		{"lost", `a:=make(chan item);b:=make(chan item);go idle(a,b);n:=0
select{case a<-next(&n):return;case b<-next(&n):return;default:}
if n!=2{return}`},
		{"won", `a:=make(chan item);b:=make(chan item,1);go idle(a,b);n:=0
select{case a<-next(&n):return;case b<-next(&n):default:return}
x:=<-b
if n!=2||x.D[1]!=2{return}`},
		{"mixed", `a:=make(chan item,1);b:=make(chan *int);go mixed(a,b);n:=0
select{case a<-next(&n):case b<-new(42):return;default:return}
x:=<-a
if n!=1||x.D[1]!=1{return}`},
		{"mixed winner", `a:=make(chan item);b:=make(chan *int,1);go mixed(a,b);n:=0
select{case a<-next(&n):return;case b<-new(42):default:return}
p:=<-b
if n!=1||*p!=42{return}`},
		{"receive", `a:=make(chan item,1);b:=make(chan item);go idle(a,b)
a<-value(42)
select{case x,ok:=<-a:if !ok||!good(x){return};case <-b:return;default:return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+decl+"func main(){"+tc.body+";println(\"ok\")}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

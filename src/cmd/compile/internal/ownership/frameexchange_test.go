// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerFrameExchange(t *testing.T) {
	for _, tc := range []struct{ name, body, driver string }{
		{"loop view", `s:=leaf.New();for range 2{v:=s[:];ch<-len(s);s=append(s,1);ch<-int(leaf.Sum(v))}`, "if <-ch!=7|| <-ch!=0|| <-ch!=8|| <-ch!=1{return}"},
		{"borrow across growth", `s:=leaf.New();v:=s[:];ch<-len(s);s=append(s,1);ch<-int(leaf.Sum(v))`, "if <-ch!=7|| <-ch!=0{return}"},
		{"replacement", `s:=leaf.New();ch<-len(s);s=leaf.New();ch<-len(s)`, `if <-ch!=7|| <-ch!=7{return}`},
		{"factory", `s:=leaf.New();ch<-len(s)`, `if <-ch!=7{return}`},
		{"receive", `s:=leaf.New();i:=<-ch;s[0]=leaf.Word(i);ch<-int(leaf.Sum(s))`, `ch<-42;if <-ch!=42{return}`},
		{"grow", `s:=leaf.New();for i:=range 8300{s=append(s,leaf.Word(i))};ch<-len(s);<-ch;ch<-int(leaf.Sum(s))`, `if <-ch!=8307{return};ch<-1;if <-ch!=8300*8299/2%65536{return}`},
		{"nested", `a:=leaf.New();for i:=range 4{b:=leaf.Spare();b=append(b,byte(i));ch<-len(a)+len(b)}`, `for range 4{if <-ch!=8{return}}`},
		{"sized", `k:="key";s:=make([]byte,len(k));copy(s,k);ch<-len(s)`, `if <-ch!=3{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(ch chan int){_=leaf.Word(0);`+tc.body+`}
func main(){ch:=make(chan int);go worker(ch);`+tc.driver+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerFrameReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"stale view", `s:=leaf.New();v:=s[:];ch<-len(s);s=leaf.New();ch<-len(v)`},
		{"send address", `s:=leaf.New();ch<-&s[0]`},
		{"spawn", `s:=leaf.New();go func(){ch<-len(s)}()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf)
			typ := "int"
			if tc.name == "send address" {
				typ = "*leaf.Word"
			}
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(ch chan `+typ+`){`+tc.body+`}
func main(){ch:=make(chan `+typ+`);go worker(ch);_= <-ch}`)
			rejectProfiles(t, dir)
		})
	}
}

// Each message crosses the scheduler as a word. Verify field packing,
// conversion and bit preservation on both sides of an allocation.
func TestWorkerFrameWords(t *testing.T) {
	for _, tc := range []struct{ name, typ, value, verify string }{
		{"bool", "bool", "true", "v"},
		{"float32", "float32", "1.25", "v==1.25"},
		{"float64", "float64", "-4.5", "v==-4.5"},
		{"float pair", "struct{a,b float32}", "word{1.25,-3.75}", "v.a==1.25&&v.b==-3.75"},
		{"array", "[2]uint16", "word{42,13}", "v[0]==42&&v[1]==13"},
		{"integer", "int64", "-1", "v==-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type word `+tc.typ+`
func echo(in <-chan word,out chan<- word){
	s:=leaf.New()
	s[0]=1
	v:=<-in
	if leaf.Sum(s)==1{out<-v}
}
func main(){
	in:=make(chan word);out:=make(chan word)
	go echo(in,out)
	in<-`+tc.value+`
	v:=<-out
	if `+tc.verify+`{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// Each arm keeps the same slice live through the wait. The worker
// reads it again after the exchange and relinquishes it on return.
func TestWorkerFrameSelect(t *testing.T) {
	for _, tc := range []struct{ name, body, driver string }{
		{"receive", "select{case x:= <-in:s[0]=leaf.Word(x);case <-other:return}", "in<-42"},
		{"send", "s[0]=42;select{case out<-int(leaf.Sum(s)):case <-other:return}", "if <-out!=42{return}"},
		{"duplicate", "select{case x:= <-in:s[0]=leaf.Word(x);case y:= <-in:s[0]=leaf.Word(y)}", "in<-42"},
		{"default", "select{case <-other:return;default:s[0]=42}", ""},
		{"multiple default", "select{case <-in:return;case <-other:return;default:s[0]=42}", ""},
		{"status", "x,ok:= <-in;if !ok{return};s[0]=leaf.Word(x)", "in<-42"},
		{"assign status", "x,ok:=0,false;x,ok= <-in;if !ok{return};s[0]=leaf.Word(x)", "in<-42"},
		{"assign closed", "x,ok:=1,true;x,ok= <-in;if ok||x!=0{return};s[0]=42", "close(in)"},
		{"select assignment", "x,ok:=0,false;select{case x,ok= <-in:case <-other:return};if !ok{return};s[0]=leaf.Word(x)", "in<-42"},
		{"closed", "x,ok:= <-in;if ok||x!=0{return};s[0]=42", "close(in)"},
		{"selected status", "select{case x,ok:= <-in:if !ok{return};s[0]=leaf.Word(x);case <-other:return}", "in<-42"},
		{"selected close", "select{case _,ok:= <-in:if ok{return};s[0]=42;case <-other:return}", "close(in)"},
		{"drain", "for x:=range in{s[0]+=leaf.Word(x)}", "in<-40;in<-2;close(in)"},
		{"channel information", "if cap(in)==0 && len(in)==0{s[0]=42}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in,other <-chan int,out chan<- int){
	s:=leaf.New()
	`+tc.body+`
	out<-int(leaf.Sum(s))
	close(out)
}
func main(){
	in:=make(chan int)
	other:=make(chan int)
	out:=make(chan int)
	go worker(in,other,out)
	`+tc.driver+`
	if <-out!=42{return}
	if _,ok:= <-out;!ok{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerFrameRepeatedDestination(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", fixedLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in <-chan bool,out chan<- int){
	s:=leaf.New()
	x:=false
	x,x= <-in
	if x{s[0]=42}
	out<-int(leaf.Sum(s))
}
func main(){
	in:=make(chan bool)
	out:=make(chan int)
	go worker(in,out)
	in<-false
	if <-out==42{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

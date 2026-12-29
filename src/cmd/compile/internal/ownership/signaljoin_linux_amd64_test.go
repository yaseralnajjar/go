// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestSignaledClose(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(i int,out chan<- []byte,done chan<- struct{}){
	b:=make([]byte,1,4101)
	b[0]=byte(i)
	out<-b
	done<-struct{}{}
}
func main(){
	out:=make(chan []byte,64)
	done:=make(chan struct{})
	for i:=range 64{go produce(i,out,done)}
	for range 64{<-done}
	close(out)
	var seen uint64
	for b:=range out{
		if len(b)!=1{return}
		seen|=uint64(1)<<b[0]
	}
	if seen==^uint64(0){println("ok")}
}`)
	checkProjection(t, dir, 4101, 64)
}

func TestSignaledCloseBranches(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func produce(i int,out chan<- int,done chan<- bool){
	if i==0{done<-false;return}
	out<-i
	done<-true
}
func main(){
	out:=make(chan int,3)
	done:=make(chan bool,3)
	go produce(0,out,done)
	go produce(21,out,done)
	go produce(21,out,done)
	<-done
	for range 2{<-done}
	close(out)
	total:=0
	for x:=range out{total+=x}
	println(total)
}`)
	checkProfiles(t, dir, "42\n")
}

func TestRejectSignaledClose(t *testing.T) {
	const launch = "for i:=range 4{go produce(i,out,done)};"
	const wait = "for range 4{<-done};"
	const signal = "out<-i;done<-true"
	for _, tc := range []struct{ name, worker, main string }{
		{"early", "done<-true;out<-i", launch + wait},
		{"one path", "if i==0{done<-true};out<-i;done<-true", launch + wait},
		{"double", signal + ";done<-true", launch + wait},
		{"backedge", "for range 2{out<-i;done<-true}", launch + wait},
		{"late select", signal + ";select{case out<-i:default:}", launch + wait},
		{"short", signal, launch + "for range 3{<-done};"},
		{"break", signal, launch + "for range 4{<-done;break};"},
		{"skipped", signal, launch + "if len(out)==0{" + wait + "};"},
		{"extra sender", signal, launch + "done<-true;" + wait},
		{"closed signal", signal, launch + "close(done);" + wait},
		{"after wait", signal, launch + wait + "go produce(4,out,done);"},
		{"wrong handle", signal, launch + "other:=make(chan bool,4);for range 4{<-other};"},
		{"alias", signal, launch + "also:=done;also<-true;" + wait},
		{"child", "if i==0{go produce(1,out,done)};" + signal, launch + wait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func produce(i int,out chan<- int,done chan<- bool){`+tc.worker+`}
func main(){
	out:=make(chan int,8)
	done:=make(chan bool,8)
	`+tc.main+`
	close(out)
}`)
			rejectProfilesWith(t, dir, "cannot prove exclusive close")
		})
	}
}

func TestTreeSignals(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func leaf(i int,out,done chan int,j int){
 p:=i*4+j
 out<-p
 done<-1
}
func relay(out chan int,i int,done chan int){
 for j:=range 4{go leaf(i,out,done,j)}
 done<-1
}
func root(out,done chan int){
 for i:=range 3{go relay(out,i,done)}
 done<-1
}
func main(){
 out:=make(chan int,24)
 done:=make(chan int)
 for range 2{go root(out,done)}
 for range 12{<-done}
 for range 20{<-done}
 close(out)
 total:=0
 for n:=range out{total+=n}
 println(total)
}`)
	checkProfiles(t, dir, "132\n")
}

func TestTreeSignalsReject(t *testing.T) {
	for _, tc := range []struct{ name, leaf, parent, wait string }{
		{"only parent", "out<-1", "done<-1", "<-done"},
		{"early leaf", "done<-1;out<-1", "done<-1", "for range 4{<-done}"},
		{"duplicate leaf", "out<-1;done<-1;done<-1", "done<-1", "for range 4{<-done}"},
		{"late parent", "out<-1;done<-1", "done<-1;out<-1", "for range 4{<-done}"},
		{"missing child", "out<-1;done<-1", "done<-1", "for range 3{<-done}"},
		{"alias", "out<-1;done<-1", "other:=done;other<-1;done<-1", "for range 4{<-done}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func leaf(out,done chan int){`+tc.leaf+`}
func root(out,done chan int){for range 3{go leaf(out,done)};`+tc.parent+`}
func main(){
 out:=make(chan int,4)
 done:=make(chan int,8)
 go root(out,done)
 `+tc.wait+`
 close(out)
}`)
			rejectProfilesWith(t, dir, "cannot prove exclusive close")
		})
	}
}

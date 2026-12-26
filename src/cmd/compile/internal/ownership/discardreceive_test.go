// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"testing"
)

func TestDiscardPointer(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"receive", "<-a;_=<-a;<-a;_=<-a"},
		{"select", "select{case <-a:case <-b:return};select{case _= <-a:case <-b:return};select{case <-a:case <-b:return}"},
		{"status", "_,ok:=<-a;if !ok{return};_,ok=<-a;if !ok{return};_,ok=<-a;if ok{return}"},
		{"status in condition", "if _,ok:=<-a;!ok{return};_,_=<-a;if _,ok:=<-a;ok{return}"},
		{"status in select", "select{case _,ok:=<-a:if !ok{return};case <-b:return};_,_=<-a;select{case _,ok:=<-a:if ok{return};case <-b:return}"},
		{"assignment in select", "ok:=false;select{case _,ok=<-a:case <-b:return};if !ok{return};_,_=<-a;select{case _,ok=<-a:case <-b:return};if ok{return}"},
		{"range", "count:=0;for range a{count++;if count==1{continue}};if count!=2{return}"},
		{"break", "for range a{break};<-a"},
		{"empty range", "<-a;<-a;for range a{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(a,b chan *int){
 p:=new(int);a<-p
 q:=new(int);a<-q
 close(a)
}
func main(){
 a:=make(chan *int,1)
 b:=make(chan *int)
 go send(a,b)
 `+tc.code+`
 println("ok")
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestDiscardPointerWorker(t *testing.T) {
	for _, capacity := range []int{0, 1, 1025} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func consume(a <-chan *int,b chan<- int){
 <-a
 count:=1
 for range a{count++}
 _= <-a
 b<-count
}
func main(){
 a:=make(chan *int,%d)
 b:=make(chan int)
 go consume(a,b)
 for range 2049{p:=new(int);a<-p}
 close(a)
 if <-b==2049{println("ok")}
}`, capacity))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestPrivatePointerDiscard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 q:=make(chan *int,2)
 a:=new(int)
 b:=new(int)
 *b=42
 q<-a
 q<-b
 _,ok:=<-q
 if !ok{return}
 c:=new(int)
 q<-c
 close(q)
 p:=<-q
 _,ok=<-q
 if !ok{return}
 _,ok=<-q
 _,_=<-q
 <-q
 if !ok&&len(q)==0&&*p==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

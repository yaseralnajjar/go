// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestIndexedReceiveRelease(t *testing.T) {
	const pages = `package main
type page [2048]int
//go:noinline
func cell(i int)*page{p:=new(page);p[0]=i;return p}
`
	const private = `func run(i int) {
	defer func(){if recover()!=nil{println("pass")}}()
	var a []*page
	a=append(a,cell(1))
	c:=make(chan *page,1)
	p:=cell(2)
	c<-p
	a[i]=<-c
	if a[0][0]==2{println("pass")}
}
`
	const shared = `func worker(c chan *page){p:=cell(2);c<-p}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	c:=make(chan *page)
	go worker(c)
	var a []*page
	a=append(a,cell(1))
`
	const choice = `func worker(c,d chan *page){p:=cell(2);c<-p}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	c:=make(chan *page)
	d:=make(chan *page)
	go worker(c,d)
	var a []*page
	a=append(a,cell(1))
	i:=len(a)
`
	const waitChoice = `func worker(c,d chan *page,ready chan int){
	var a []*page
	a=append(a,cell(1))
	ready<-1
	select{case a[0]=<-c:case a[0]=<-d:}
	println("late")
}
func main(){
	c:=make(chan *page)
	d:=make(chan *page)
	ready:=make(chan int)
	go worker(c,d,ready)
	<-ready
`
	const wait = `func worker(c chan *page, ready chan int){
	var a []*page
	a=append(a,cell(1))
	ready<-1
	a[0]=<-c
	println("late")
}
func main(){
	c:=make(chan *page)
	ready:=make(chan int)
	go worker(c,ready)
	<-ready
`
	for _, tc := range []struct{ name, body, events string }{
		{"literal parked", `func main(){
 c:=make(chan *page)
 ready:=make(chan int)
 x:=1
 go func(){
  var a []*page
  a=append(a,cell(x))
  ready<-1
  a[0]=<-c
  println("late")
 }()
 <-ready
 println("pass")
}`, "A B 1 write -1 -B -A"},
		{"generic delivered", `func send[T ~int](c chan<- *page,x T){p:=cell(int(x));c<-p}
func main(){
 c:=make(chan *page)
 go send(c,2)
 var a []*page
 a=append(a,cell(1))
 a[0]=<-c
 if a[0][0]==2{println("pass")}
}`, "A 1 B 2 -B -1 write -2 -A"},
		{"private success", private + "func main(){run(0)}", "1 2 -1 write -2"},
		{"private negative", private + "func main(){run(-1)}", "1 2 write -2 -1"},
		{"private high", private + "func main(){run(1)}", "1 2 write -2 -1"},
		{"shared success", shared + `a[0]=<-c;if a[0][0]==2{println("pass")}}`, "A 1 B 2 -B -1 write -2 -A"},
		{"shared high", shared + `i:=len(a);a[i]=<-c}`, "A 1 B 2 -B write -2 -1 -A"},
		{"select success", choice + `select{case a[0]=<-c:case a[i]=<-d:};if a[0][0]==2{println("pass")}}`, "A 1 B 2 -B -1 write -2 -A"},
		{"select fault", choice + `select{case a[i]=<-c:case a[0]=<-d:}}`, "A 1 B 2 -B write -2 -1 -A"},
		{"select parked", waitChoice + `println("pass")}`, "A B 1 write -1 -B -A"},
		{"select matched", waitChoice + `p:=cell(2);d<-p;println("pass")}`, "A B 1 2 write -2 -1 -B -A"},
		{"parked", wait + `println("pass")}`, "A B 1 write -1 -B -A"},
		{"matched", wait + `p:=cell(2);c<-p;println("pass")}`, "A B 1 2 write -2 -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", pages+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestIndexedReceive(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"private scalar", `func get(i int)(r int){
	defer func(){if recover()!=nil{r=9}}()
	c:=make(chan int,1)
	c<-37
	var a [1]int
	a[i]=<-c
	return a[0]
}
func main(){if get(0)==37&&get(-1)==9&&get(1)==9{println("pass")}}`},
		{"signed width", `func get(i int8)(r int){
	defer func(){if recover()!=nil{r=9}}()
	var a []*int
	a=append(a,cell(3))
	c:=make(chan *int,1)
	p:=cell(37)
	c<-p
	a[i]=<-c
	return *a[0]
}
func main(){if get(0)==37&&get(-128)==9&&get(127)==9{println("pass")}}`},
		{"unsigned width", `func get(i uint64)(r int){
	defer func(){if recover()!=nil{r=9}}()
	var a []*int
	a=append(a,cell(3))
	c:=make(chan *int,1)
	p:=cell(37)
	c<-p
	a[i]=<-c
	return *a[0]
}
func main(){if get(0)==37&&get(^uint64(0))==9&&get(1<<63)==9{println("pass")}}`},
		{"propagate failure", `func get(i int)int {
	var a []*int
	a=append(a,cell(3))
	c:=make(chan *int,1)
	p:=cell(37)
	c<-p
	a[i]=<-c
	return *a[0]
}
func run(i int)(r int){
	defer func(){if recover()!=nil{r=9}}()
	r=get(i)
	return
}
func main(){if run(0)==37&&run(-1)==9&&run(1)==9{println("pass")}}`},
		{"private pointer", `func get(i int)(r int){
	defer func(){if recover()!=nil{r=9}}()
	var a []*int
	a=append(a,cell(3))
	c:=make(chan *int,1)
	p:=cell(37)
	c<-p
	a[i]=<-c
	return *a[0]
}
func main(){if get(0)==37&&get(-1)==9&&get(1)==9{println("pass")}}`},
		{"shared scalar", `func worker(c chan int){c<-37;c<-41}
func main(){
	c:=make(chan int)
	go worker(c)
	a:=make([]int,2)
	for i:=range a{a[i]=<-c}
	if a[0]==37&&a[1]==41{println("pass")}
}`},
		{"shared pointer", `func worker(c chan *int){p:=cell(37);q:=cell(41);c<-p;c<-q}
func main(){
	c:=make(chan *int)
	go worker(c)
	var a []*int
	a=append(a,new(int))
	a=append(a,new(int))
	for i:=range a{a[i]=<-c}
	if *a[0]==37&&*a[1]==41{println("pass")}
}`},
		{"select scalar", `func worker(c,d chan int){c<-37}
func main(){
	c:=make(chan int)
	d:=make(chan int)
	go worker(c,d)
	var a [2]int
	select{case a[1]=<-c:case a[0]=<-d:}
	if a[0]==0&&a[1]==37{println("pass")}
}`},
		{"select pointer", `func worker(c,d chan *int){p:=cell(37);c<-p}
func main(){
	c:=make(chan *int)
	d:=make(chan *int)
	go worker(c,d)
	var a []*int
	a=append(a,new(int))
	a=append(a,new(int))
	select{case a[1]=<-c:case a[0]=<-d:}
	if *a[0]==0&&*a[1]==37{println("pass")}
}`},
		{"select failure", `func worker(c,d chan *int){p:=cell(37);c<-p}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	c:=make(chan *int)
	d:=make(chan *int)
	go worker(c,d)
	var a []*int
	a=append(a,new(int))
	i:=len(a)
	select{case a[i]=<-c:case a[0]=<-d:}
}`},
		{"losing index", `func worker(c,d chan *int){p:=cell(37);c<-p}
func main(){
	defer func(){if recover()!=nil{println("bad")}}()
	c:=make(chan *int)
	d:=make(chan *int)
	go worker(c,d)
	var a []*int
	a=append(a,new(int))
	i:=-1
	select{case a[0]=<-c:case a[i]=<-d:}
	if *a[0]==37{println("pass")}
}`},
		{"shared fault", `func worker(c chan *int){p:=cell(9);c<-p}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	c:=make(chan *int)
	go worker(c)
	var a []*int
	a=append(a,cell(7))
	i:=-1
	a[i]=<-c
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc cell(i int)*int{p:=new(int);*p=i;return p}\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestIndexedReceiveReject(t *testing.T) {
	const prefix = `package main
func read(x *int){_=*x}
func index()int{return 0}
func worker(c,d chan *int){p:=new(int);c<-p}
func main(){
	c:=make(chan *int)
	d:=make(chan *int)
	go worker(c,d)
	var a []*int
	a=append(a,new(int))
`
	for _, tc := range []struct{ name, body string }{
		{"live alias", "p:=a[0];a[0]=<-c;read(p)"},
		{"deferred alias", "defer read(a[0]);a[0]=<-c"},
		{"selected alias", "p:=a[0];select{case a[0]=<-c:case a[0]=<-d:};read(p)"},
		{"range alias", "for i,p:=range a{a[i]=<-c;read(p)}"},
		{"unchecked bounds", "i:=len(a);a[i]=<-c"},
		{"index call", "a[index()]=<-c"},
		{"index call in select", "select{case a[index()]=<-c:case a[0]=<-d:}"},
		{"closed receive", "q:=make(chan *int,1);close(q);a[0]=<-q"},
		{"empty receive", "q:=make(chan *int,1);a[0]=<-q"},
		{"comma ok", "var ok bool;a[0],ok=<-c;_=ok"},
		{"status in select", "var ok bool;select{case a[0],ok=<-c:case a[0]=<-d:};_=ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

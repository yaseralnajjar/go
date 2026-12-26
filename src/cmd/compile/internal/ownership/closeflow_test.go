// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestChannelClosePaths(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"conditional", "if len(c)==0 {close(c)}"},
		{"alternate", "if len(c)==0 {close(c)} else {c<-2;close(c)}"},
		{"retire", "if len(c)==0 {close(c);return};c<-2;close(c)"},
		{"switch", "switch len(c){case 0:close(c);default:c<-3;close(c)}"},
		{"loop", "for {close(c);break}"},
		{"labeled", "outer: for {switch len(c){case 0:close(c);break outer};c<-1}"},
		{"select", "select{case c<-1:close(c);default:close(c)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func finish(c chan int){`+tc.body+`}
func main(){c:=make(chan int);go finish(c);for range c{};println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChannelClosePointerPaths(t *testing.T) {
	const source = `package main
func watch(c <-chan *int, done chan<- int){for range c{};done<-1}
func main(){
	c:=make(chan *int)
	done:=make(chan int)
	go watch(c,done)
	if len(c)==0{close(c)}
`
	for _, tc := range []struct {
		name, body string
		safe       bool
	}{
		{"guarded", "select{case p,ok:=<-c:if ok{println(*p)}}", true},
		{"unguarded", "p:=<-c;println(*p)", false},
		{"second receive", "select{case _,ok:=<-c:if !ok{p:=<-c;println(*p)}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", source+tc.body+`
	<-done
	println("pass")
}`)
			if tc.safe {
				checkProfiles(t, dir, "pass\n")
			} else {
				rejectProfilesWith(t, dir, "cannot prove exclusive close")
			}
		})
	}
}

// Closing the input must be safe even when the caller exits before
// any of the grandchildren runs. Each receiver publishes a partial sum.
func TestChildDrain(t *testing.T) {
	const workers = `package main
func drain(c chan *int, out chan int){
 sum:=0
 for p:=range c{sum+=*p}
 out<-sum
}
func relay(c chan *int,out chan int){
 for range 2{go drain(c,out)}
}
`
	for _, tc := range []struct{ name, parent, main string }{
		{"main", "go relay(c,out);go relay(c,out)", "close(c)"},
		{"parent", "go relay(c,out);go relay(c,out);close(c)", ""},
		{"defer", "defer close(c);for range 2{go relay(c,out)}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", workers+`
func parent(c chan *int,out chan int){`+tc.parent+`}
func main(){
 c:=make(chan *int,2)
 out:=make(chan int)
 a:=new(19);b:=new(23)
 c<-a;c<-b
 go parent(c,out)
 `+tc.main+`
 total:=0
 for range 4{total+= <-out}
 if total==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChildCloseReject(t *testing.T) {
	for _, tc := range []struct{ name, leaf, root, main string }{
		{"send", "p:=new(int);c<-p", "go relay(c,n)", "close(c)"},
		{"conditional", "if n>0{p:=new(int);c<-p}", "go relay(c,n)", "close(c)"},
		{"select", "p:=new(int);select{case c<-p:default:}", "go relay(c,n)", "close(c)"},
		{"unguarded", "p:=<-c;println(*p)", "go relay(c,n)", "close(c)"},
		{"parent close", "p:=new(int);c<-p", "go relay(c,n);close(c)", ""},
		{"parent defer", "p:=<-c;println(*p)", "defer close(c);go relay(c,n)", ""},
		{"repeated close", "close(c)", "go relay(c,n)", ""},
		{"sibling", "p:=<-c;println(*p)", "go relay(c,n)", "go func(){close(c)}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func leaf(c chan *int,n int){`+tc.leaf+`}
func relay(c chan *int,n int){for i:=range 3{go leaf(c,n+i)}}
func root(c chan *int,n int){`+tc.root+`}
func main(){c:=make(chan *int,4);go root(c,1);`+tc.main+`}`)
			rejectProfilesWith(t, dir, "exclusive close")
		})
	}
}

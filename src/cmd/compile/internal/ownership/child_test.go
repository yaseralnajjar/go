// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestChildLaunch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func child(c chan int,i int){c<-i}
func parent(c chan int,i int){go child(c,i);c<-i}
func main(){
 c:=make(chan int,7)
 for i:=range 97{go parent(c,i)}
 sum:=0
 for range 194{sum+=<-c}
 if sum==97*96{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestChildCapture(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"after_send", `
func child(c chan int){c<-2}
func parent(c chan int){c<-1;go child(c)}
func main(){
 c:=make(chan int)
 go parent(c)
 x:=<-c
 y:=<-c
 if x==1&&y==2{println("ok")}
}`},
		{"multiple_handles", `
func child(c,d chan int,n int){v:=<-c;d<-n+v}
func parent(c,d chan int,n int){go child(c,d,n);c<-n}
func main(){
 c:=make(chan int)
 d:=make(chan int)
 go parent(c,d,17)
 x:=<-d
 go parent(c,d,23)
 y:=<-d
 if x==34&&y==46{println("ok")}
}`},
		{"pointer", `
func child(c chan *int){p:=new(int);*p=42;c<-p}
func parent(c chan *int){go child(c)}
func main(){
 c:=make(chan *int,1)
 go parent(c)
 p:=<-c
 if *p==42{println("ok")}
}`},
		{"interleave", `
func child(c chan int,n int){c<-n}
func parent(c chan int,n int){go child(c,n)}
func other(c chan int,n int){c<-n}
func main(){
 n:=119
 c:=make(chan int)
 for i:=range n{go parent(c,i)}
 total:=<-c
 go other(c,100)
 for range n{v:=<-c;total+=v}
 if total==100+n*(n-1)/2{println("ok")}
}

`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestChildLaunchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"changed", "n++;go child(c,n)"},
		{"changed_after", "go child(c,n);n++;c<-n"},
		{"offset", "go child(c,n+1)"},
		{"stale", "q:=n;go child(c,q)"},
		{"two", "go child(c,n);go child(c,n)"},
		{"indirect", "f:=child;go f(c,n)"},
		{"recursive", "go parent(c,n)"},
		{"loop", "for range 2{go child(c,n)}"},
		{"conditional", "if n>0{go child(c,n)}"},
		{"grandchild", "go other(c,n)"},
		{"close", "go child(c,n);close(c)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func child(c chan int,n int){c<-n}
func other(c chan int,n int){go child(c,n)}
func parent(c chan int,n int){`+tc.body+`}
func main(){c:=make(chan int);go parent(c,9);println(<-c)}`)
			rejectProfiles(t, dir)
		})
	}
}

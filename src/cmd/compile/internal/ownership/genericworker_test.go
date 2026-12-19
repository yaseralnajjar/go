// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestGenericWorker(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"group", `func w[T ~int](c chan<- T,x T){c<-x}
func main(){c:=make(chan int);for i:=range 8{go w[int](c,i)};n:=0;for range 8{n+=<-c};if n==28{println("pass")}}`},
		{"two shapes", `func w[T ~int|~uint8,S ~int8](c chan<- T,x T,y S){c<-x+T(y)}
func main(){c:=make(chan int);d:=make(chan uint8);go w(c,31,int8(11));go w(d,uint8(21),int8(21));if <-c==42{if <-d==42{println("pass")}}}`},
		{"constant", `func w[T ~int](c chan T){c<-1}
func main(){c:=make(chan int);go w(c);if <-c==1{println("pass")}}`},
		{"snapshot", `func w[T ~int|~int8](c chan<- T,x T){c<-x+1}
func main(){c:=make(chan int8);go w(c,int8(41));if <-c==42{println("pass")}}`},
		{"relay", `func w[T ~int](c <-chan T,d chan<- T){x:=<-c;d<-x+1}
func main(){c:=make(chan int);d:=make(chan int);go w(c,d);c<-41;if <-d==42{println("pass")}}`},
		{"owner", `func w[T ~int](c chan *T,x T){p:=new(T);*p=x;c<-p}
func main(){c:=make(chan *int);go w(c,42);p:=<-c;if *p==42{println("pass")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestGenericWorkerImported(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Send[T ~int](c chan<- T,x T){c<-x}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){c:=make(chan int);go leaf.Send(c,42);if <-c==42{println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
}

func TestGenericWorkerReject(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"alias", `func w[T ~int](c chan T,d chan T){c<-1;d<-2}
func main(){c:=make(chan int);go w(c,c);<-c}`, "worker channel arguments must be distinct"},
		{"unbounded", `func w[T ~int](c chan T){for {c<-1}}
func main(){c:=make(chan int);go w(c);<-c}`, "worker reaches potentially unbounded function"},
		{"direct call", `func w[T ~int](c chan T){c<-1}
func main(){c:=make(chan int);go w(c);w(c)}`, "channel arguments require a direct worker launch"},
		{"moved", `func w[T ~int](c chan *T){p:=new(T);c<-p;c<-p}
func main(){c:=make(chan *int);go w(c);p:=<-c;_=*p}`, "cannot move a borrow or a moved owner"},
		{"state", `var x int
func w[T ~int](c chan T){x++;c<-1}
func main(){c:=make(chan int);go w(c);<-c}`, "worker reaches package state"},
		{"many closers", `func w[T ~int](c chan T){c<-1;close(c)}
func main(){c:=make(chan int);go w(c);go w(c);<-c}`, "cannot prove exclusive close"},
		{"nested", `func id[T ~int](v T)T{return v}
func w[T ~int](c chan T,x T){c<-id(x)}
func main(){c:=make(chan int);go w(c,42);<-c}`, "worker adapter references unsupported data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

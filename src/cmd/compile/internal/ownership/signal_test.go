// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const signalSource = `package main
type Signal struct{}
func signal(c chan<- struct{}) { c<-struct{}{} }
func main() {`

func TestChannelSignal(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nonempty", `c:=make(chan struct{n int},1);c<-struct{n int}{1};close(c);x,ok:=<-c;y,more:=<-c;if ok&&x.n==1&&!more&&y.n==0{println("pass")}`},
		{"private", `c:=make(chan struct{},1);c<-struct{}{};<-c;println("pass")`},
		{"closed private", `c:=make(chan Signal,2);c<-Signal{};close(c);_,a:=<-c;_,b:=<-c;if a&&!b{println("pass")}`},
		{"shared", `c:=make(chan struct{});go signal(c);<-c;println("pass")`},
		{"named", `c:=make(chan Signal,1);go func(){var x Signal;c<-x}();v,ok:=<-c;_=v;if ok{println("pass")}`},
		{"broadcast", `c:=make(chan struct{});done:=make(chan struct{},8);for range 8{go func(){<-c;done<-struct{}{}}()};close(c);for range 8{<-done};println("pass")`},
		{"drain", `c:=make(chan struct{},2);go func(){for range 16{c<-struct{}{}};close(c)}();n:=0;for range c{n++};if n==16{println("pass")}`},
		{"select", `c:=make(chan struct{});d:=make(chan struct{});go func(){select{case c<-struct{}{}:case <-d:}}();<-c;println("pass")`},
		{"default", `c:=make(chan struct{});go func(){<-c}();select{case c<-struct{}{}:println("pass");default:println("pass")}`},
		{"closed select", `c:=make(chan struct{});d:=make(chan struct{});go func(){close(c);<-d}();select{case _,ok:=<-c:if !ok{println("pass")};case <-d:}`},
		{"relay", `c:=make(chan Signal);d:=make(chan Signal);go func(){v:=<-c;d<-v}();c<-Signal{};<-d;println("pass")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", signalSource+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChannelSignalReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"later send", `c:=make(chan Signal);go func(){close(c);c<-Signal{};println("later")}();<-c`},
		{"later select", `c:=make(chan Signal);go func(){close(c);select{case c<-Signal{}:default:}}();<-c`},
		{"double close", `c:=make(chan Signal);go func(){close(c);println("later");close(c)}();<-c`},
		{"two producers", `c:=make(chan Signal);go func(){close(c);println("later")}();go func(){c<-Signal{}}();<-c`},
		{"competing select", `c:=make(chan Signal);go func(){select{case <-c:case c<-Signal{}:}}();close(c)`},
		{"unguarded pointer", `c:=make(chan *int);go func(){close(c);println("later")}();p:=<-c;*p=1`},
		{"untested pointer", `c:=make(chan *int);go func(){p:=<-c;*p=1}();close(c)`},
		{"losing index", `c:=make(chan Signal);go func(){<-c}();i:=-1;var a [1]Signal;select{case c<-a[i]:default:}`},
		{"effectful", `c:=make(chan Signal);go func(){<-c}();c<-func()Signal{println("effect");return Signal{}}()`},
		{"pointer", `c:=make(chan Signal);go func(){<-c}();p:=new(Signal);c<-*p`},
		{"send after close", `c:=make(chan Signal,1);close(c);c<-Signal{}`},
		{"overfull", `c:=make(chan Signal,1);c<-Signal{};c<-Signal{}`},
		{"pointer field", `c:=make(chan struct{p *int},1);c<-struct{p *int}{new(int)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", signalSource+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestChannelCloseProof(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"scalar broadcast", `c:=make(chan int);d:=make(chan int,4);for range 4{go func(){v:=<-c;d<-v}()};close(c);n:=0;for range 4{v:=<-d;n+=v};if n==0{println("pass")}`},
		{"close then send elsewhere", `c:=make(chan int);d:=make(chan int);go func(){close(c);d<-3}();x,ok:=<-c;y:=<-d;if x==0&&!ok&&y==3{println("pass")}`},
		{"close then select", `c:=make(chan Signal);d:=make(chan int);go func(){close(c);select{case <-c:d<-1;default:d<-2}}();n:=<-d;if n==1{println("pass")}`},
		{"close then wait", `c:=make(chan Signal);d:=make(chan Signal);go func(){close(c);<-d}();<-c;d<-Signal{};println("pass")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", signalSource+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

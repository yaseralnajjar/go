// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestReturnedClosure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func pair(x,y int)func(int)int {
	return func(step int)int{
		y+=step
		x++
		return 10*x+y
	}
}
func seq(x *int)int{*x++;return *x}
func main(){
	i:=0
	f:=pair(seq(&i),seq(&i))
	g:=pair(4,0)
	if i!=2||f(2)!=24||g(1)!=51||f(3)!=37{return}
	for range 3{g(2)}
	if g(1)==98{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestClosureEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Count int
func counter(v Count, _ int) func(bool)Count {
	return func(next bool) Count {if next{v++};return v}
}
func Run(x Count) Count{
	f:=counter(x,0)
	g:=counter(x,1)
	f(true)
	g(true)
	return f(true)-g(false)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	for i:=range 50000{
		if leaf.Run(leaf.Count(i))!=1{return}
	}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestReturnedClosureRejections(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy", "f:=counter(1);g:=f;_=g()"},
		{"go", "f:=counter(1);go f()"},
		{"captured", "f:=counter(1);g:=func()int{return f()};_=g()"},
		{"factory alias", "c:=counter;f:=c(1);_=f()"},
		{"address", "f:=counter(1);_= &f"},
		{"reassign", "f:=counter(1);f=counter(2);_=f()"},
		{"inside loop", "for range 2{f:=counter(1);_=f()}"},
		{"indirect", "_=counter(0)()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func counter(x int)func()int{return func()int{x++;return x}}
func main(){`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected checked rejection: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestDeferredEnvironment(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func logger(state int)func(int){
	return func(delta int){
		state+=delta
		if state==9{println("first")}
		if state==11{println("last")}
	}
}
func run(fail bool){
	f:=logger(1)
	defer func(){if recover()!=nil{println("caught")}}()
	n:=2
	defer f(n)
	n=4
	defer f(n)
	f(4)
	if fail{panic(1)}
}
func main(){run(false);run(true)}`)
	checkProfiles(t, dir, "first\nlast\nfirst\nlast\ncaught\n")
}

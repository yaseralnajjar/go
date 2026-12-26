// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPanicObservation(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"consume", `
func run(n int) {
	defer func(){println("outer", recover()==nil)}()
	defer func(){_,ok:=recover().(string);println(ok)}()
	if n==1 {panic("stop")}
	if n==2 {panic(42)}
}
func main(){run(0);run(1);run(2)}
`, "false\nouter true\ntrue\nouter true\nfalse\nouter true\n"},
		{"status", `
func record(fail bool){println(fail)}
func run(n int) {
	defer func(){caught:=recover()!=nil;record(caught)}()
	println(8/n)
}
func main(){run(0);run(2)}
`, "true\n4\nfalse\n"},
		{"runtime", `
import "runtime"
func run(n int) {
	defer func(){_,ok:=recover().(runtime.Error);println(ok)}()
	if n==2 {panic("stop")}
	var a [1]int
	println(a[n])
}
func main(){run(0);run(1);run(2)}
`, "0\nfalse\ntrue\nfalse\n"},
		{"message", `
func div(n int)int{return 6/n}
func run(n int) {
	defer func(){if e,ok:=recover().(error);ok{println(e.Error());println(e.Error())}else{println("other")}}()
	if n<0 {println(1<<n);return}
	x:=div(n)
	println(x)
}
func main(){run(2);run(0);run(-1)}
`, "3\nother\nruntime error: integer divide by zero\nruntime error: integer divide by zero\nruntime error: negative shift amount\nruntime error: negative shift amount\n"},
		{"sentinel", `
import "errors"
var stopped = errors.New("stopped")
func run(n int) {
	defer func(){if e,ok:=recover().(error);ok{println(e.Error())}else{println("other")}}()
	if n==1 {panic(stopped)}
	if n==2 {panic("stopped")}
}
func main(){run(0);run(1);run(2)}
`, "other\nstopped\nother\n"},
		{"deferred", `
func fail(n int){if n==1{panic(1)}}
func run(n int){
	defer func(){_,ok:=recover().(int);println(ok)}()
	defer fail(n)
	if n==2{panic(2)}
}
func main(){run(0);run(1);run(2)}
`, "false\ntrue\ntrue\n"},
		{"conditional", `
func run(c bool){
	defer func(){_,ok:=recover().(string);println("outer",ok)}()
	if c {defer func(){_,ok:=recover().(int);println("inner",ok)}()}
	panic("stop")
}
func main(){run(false);run(true)}
`, "outer true\ninner false\nouter false\n"},
		{"owned", `
func run(n int)(r int){
	p:=new(int)
	*p=9
	defer func(){if _,ok:=recover().(int);ok{r=*p}}()
	if n==1{panic(n)}
	return 7
}
func main(){println(run(0));println(run(1))}
`, "7\n9\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			compareOutputs(t, dir, tc.want)
		})
	}
}

func TestPanicAcrossPackages(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "math/bits"
func Divide(hi,lo,y uint)(uint,uint) { return bits.Div(hi,lo,y) }`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"runtime")
func run(hi,lo,y uint){
	defer func(){_,ok:=recover().(runtime.Error);println(ok)}()
	q,r:=leaf.Divide(hi,lo,y)
	println(q,r)
}
func main(){run(0,17,5);run(1,17,0);run(5,0,5);run(1,0,2)}`)
	checkProfiles(t, dir, "3 2\nfalse\ntrue\ntrue\n9223372036854775808 0\nfalse\n")
}

func TestPanicObservationReject(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"dynamic", `func run(n int){defer func(){if e,ok:=recover().(error);ok{println(e.Error())}}();var a [1]int;println(a[n])}`},
		{"ambiguous", `func fail(n int){if n==1{panic("a")};panic(n)}
func run(n int){defer func(){_,ok:=recover().(string);println(ok)}();fail(n)}`},
		{"outside", `func run(n int){defer func(){if e,ok:=recover().(error);ok{}else{println(e.Error())}}();println(8/n)}`},
		{"alias", `func run(n int){defer func(){if e,ok:=recover().(error);ok{x:=e;println(x.Error())}}();println(8/n)}`},
		{"mutate", `func run(n int){defer func(){if e,ok:=recover().(error);ok{e=nil;println(e.Error())}}();println(8/n)}`},
		{"method", `type problem int
func (p problem)Error()string{println(p);return "problem"}
func run(n int){defer func(){if e,ok:=recover().(error);ok{println(e.Error())}}();panic(problem(n))}`},
		{"skipped", `func run(n int){defer func(){println(n!=0 && recover()!=nil)}();panic(n)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source+"\nfunc main(){run(1)}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("ownership: %v\n%s", err, out)
			}
		})
	}
}

// The public type and failure bit are identical, but the caller relied
// on a stronger fact about the type of the recovered value.
func TestStalePanicEffect(t *testing.T) {
	const before = "func Next(n int)int{return 8/n}"
	const after = "func Next(n int)int{if n==0{panic(1)};return 8/n}"
	const use = `defer func(){if _,ok:=recover().(error);ok{println("ok")}}();n:=leaf.Next(0);if n==0`
	checkStaleEffect(t, before, after, use, "cannot establish a single recovered type")
}

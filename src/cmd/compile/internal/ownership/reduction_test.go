// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestIntegerReductions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Count int8
func Sum(n Count) Count {if n<=0{return 7};return n+Sum(n-1)}
func Squares(n uint8) uint16 {if n==0{return 1};return Squares(n-1)+uint16(n)*uint16(n)}
func Product(n int)int{if n<=0{return 1};return n*Product(n-1)}
func Mask(n uint)uint{if n==0{return 0};return n|Mask(n-1)}
func Clear(n int)int{if n<=0{return -1};return ^n&Clear(n-1)}
func Parity(n int)int{if n<=0{return 5};return Parity(n-1)^n}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(n int)int{if n==0{return 0};return n+sum(n-1)}
func main(){
	var s leaf.Count=7
	for i:=-128;i<128;i++{
		if i>0{s+=leaf.Count(i)}
		if leaf.Sum(leaf.Count(i))!=s{return}
	}
	var sq uint16=1
	for i:=range 256{
		sq+=uint16(i*i)
		if leaf.Squares(uint8(i))!=sq{return}
	}
	if sum(0)==0 && sum(10000)==50005000 && leaf.Mask(64)==127 &&
		leaf.Clear(64)== -128 && leaf.Parity(100)==97 &&
		leaf.Product(-1)==1 && leaf.Product(10)==3628800 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestIntegerReductionBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, body, call string }{
		{"increase", "if n<=0{return 0};return f(n+1)", "_=f(4)"},
		{"mixed steps", "if n<=0{return 0};return f(n-1)+f(n)", "_=f(4)"},
		{"mutable", "if n<=0{return 0};n++;return f(n-1)", "_=f(4)"},
		{"recursive base", "if n<=0{return f(n-1)};return f(n-1)", "_=f(4)"},
		{"negative", "if n==0{return 0};return n+f(n-1)", "_=f(-1)"},
		{"unknown", "if n==0{return 0};return n+f(n-1)", "i:=log(2);_=f(i)"},
		{"skip zero", "if n==0{return 0};return n+f(n-2)", "_=f(3)"},
		{"division", "if n<=0{return 0};return 5/(n-2)+f(n-1)", "_=f(4)"},
		{"initializer", "if n=log(n);n<=0{return 0};return n+f(n-1)", "_=f(4)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc log(n int)int{println(\"called\");return n}\nfunc f(n int)int{"+tc.body+"}\nfunc main(){"+tc.call+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary control: %v\n%s", err, out)
			}
			want := "infinite cycle"
			if tc.name == "division" {
				want = "runtime.panicdivide"
			}
			for _, args := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, args...); err == nil || !strings.Contains(out, want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected %q for %v: %v\n%s", want, args, err, out)
				}
			}
		})
	}
}

// These bodies cannot be folded into one accumulator. A separate frame
// for each recursive call preserves operand order and the original seed.
func TestCheckedIntegerRecursion(t *testing.T) {
	for _, tc := range []struct{ name, body, check, want string }{
		{"non-associative", "if n<=0{return 0};return n-f(n-1)", "f(4)==2", "ok\n"},
		{"side effect", "if n<=0{return 0};return log(n)+f(n-1)", "f(4)==10", "before\ncalled\ncalled\ncalled\nok\n"},
		{"extra call", "if n<=0{return 1};return f(n-1)+f(n-1)", "f(4)==16", "ok\n"},
		{"variable seed", "if n<=0{return n};return n+f(n-1)", "f(-7)==-7 && f(4)==10", "ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func log(n int) int {if n==4{println("before")}else{println("called")};return n}
func f(n int)int{`+tc.body+`}
func main(){if `+tc.check+` {println("ok")}}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

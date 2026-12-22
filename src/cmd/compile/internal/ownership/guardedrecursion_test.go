// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestGuardedRecursion(t *testing.T) {
	for _, tc := range []struct{ name, code, check string }{
		{"steps", `func walk(n int)int{
			if n>=8{return 8+walk(n-8)}
			if n>0{return 1+walk(n-1)}
			return 0
		}`, `walk(129)==129&&walk(-2)==0`},
		{"joined guards", `func walk(n uint,f bool)uint{
			if f{if n<3{return n}}else if n<=1{return n}
			return 2+walk(n-2,!f)
		}`, `walk(99,true)==99&&walk(66,false)==66`},
		{"switch", `func walk(n uint)uint{
			switch {
			case n>=4:return 4+walk(n-4)
			case n>=2:return 2+walk(n-2)
			default:return n
			}
		}`, `walk(91)==91`},
		{"nested", `func walk(n int)int{
			k:=n
			if 0<k{
				if k>1{return walk(k-2)+2}
				return walk(k-1)+1
			}
			return 0
		}`, `walk(63)==63&&walk(-1)==0`},
		{"short circuit", `func walk(n int)bool{
			if n>0&&walk(n-1){return true}
			return n==0
		}`, `walk(47)&&!walk(-1)`},
		{"loop", `func walk(n uint)uint{
			for n>0{return 1+walk(n-1)}
			return 0
		}`, `walk(103)==103`},
		{"different positions", `func first(x,n int)int{
			if x==0{return 0}
			if n>0{return second(n,x)}
			return x
		}
		func second(n,x int)int{
			if n>=2{return first(x,n-2)+2}
			if n>0{return first(x,n-1)+1}
			return x
		}`, `first(4,39)==43&&first(0,37)==0`},
		{"borrow", `func walk(src []byte)int{
			if len(src)>1{return int(src[0])+int(src[1])+walk(src[2:])}
			if len(src)>0{return int(src[0])}
			return 0
		}`, `walk([]byte{1,2,3,4,5})==15&&walk(nil)==0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code+"\nfunc main(){if "+tc.check+`{println("ok")}}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestGuardedRecursionReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"weak path", "if f{if n<3{return 0}}else if n<1{return 0};return walk(n-2,f)"},
		{"guard after call", "x:=walk(n-1,f);if n==0{return 0};return x"},
		{"guard on one operand", "if f||n>0{return walk(n-1,f)};return 0"},
		{"reversed short circuit", "if walk(n-1,f)>0&&n>0{return 1};return 0"},
		{"fallthrough", "switch {case f:fallthrough;case n>0:return walk(n-1,f)};return 0"},
		{"assignment", "x:=n;if x>0{x=0;return walk(x-1,f)};return 0"},
		{"loop exit", "for n>0{break};return walk(n-1,f)"},
		{"sibling", "if n>3{return walk(n-3,f)};if n>0{return walk(n-2,f)};return 0"},
		{"same value", "if n>2{return walk(n-2,f)};if n>0{return walk(n,f)};return 0"},
		{"condition initializer", "if x:=walk(n-1,f);n>0{return x};return 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc walk(n uint,f bool)uint{"+tc.body+"}\nfunc main(){println(walk(3,true))}")
			rejectProfilesWith(t, dir, "unbounded call chain")
		})
	}
}

// The zero test in step depends on nonnegative inputs. A strict
// decrease supplies that fact. Relays have to propagate it to all callers.
func TestRecursiveRelay(t *testing.T) {
	const cycle = `
func start(n int)int{return middle(1,n)}
func middle(k,n int)int{return step(n)+k}
func step(n int)int{if n==0{return 0};return start(n-1)}
`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"all entries", "if start(9)==10&&middle(2,4)==6&&step(5)==5{println(42)}", true},
		{"negative first", "_=start(-1)", false},
		{"negative middle", "_=start(2);_=middle(3,-1)", false},
		{"negative last", "_=step(-1)", false},
		{"mixed", "_=start(6);_=start(-2)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cycle+"func main(){"+tc.body+"}")
			if tc.valid {
				checkProfiles(t, dir, "42\n")
			} else {
				rejectProfilesWith(t, dir, "unbounded call chain")
			}
		})
	}
	t.Run("guarded entry", func(t *testing.T) {
		dir := setup(t)
		write(t, dir, "main.go", `package main
func start(n int)int{if n<0{return 0};return step(n)}
func step(n int)int{if n==0{return 0};return start(n-1)+1}
func main(){println(start(-9),start(11))}`)
		checkProfiles(t, dir, "0 11\n")
	})
}

// A successful suffix operation never exposes spare capacity. It
// need not remove any bytes. Every cycle must still have a strict edge.
func TestRecursiveSuffixRelay(t *testing.T) {
	for _, tc := range []struct {
		name, first, next string
		valid             bool
	}{
		{"progress", "if len(p)==0{return 0};return 1+next(p[1:],0)", "return walk(p[i:])", true},
		{"empty", "return next(p[len(p):],0)", "return walk(p[i:])", false},
		{"no progress", "if len(p)==0{return 0};return next(p,0)", "return walk(p[i:])", false},
		{"capacity", "if len(p)==0{return 0};return next(p[1:],0)", "return walk(p[:cap(p)])", false},
		{"bypass", "if len(p)==0{return 0};return next(p[1:],0)", "if i==0{return next(p,0)};return walk(p[i:])", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func walk(p []byte)int{`+tc.first+`}
func next(p []byte,i int)int{if i<0||i>len(p){return 0};`+tc.next+`}
func main(){println(walk([]byte{1,2,3}))}`)
			if tc.valid {
				checkProfiles(t, dir, "3\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

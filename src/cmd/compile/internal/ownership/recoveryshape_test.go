// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The output is a named scalar in the caller, a shape in the callee.
// The hidden failure bit must never be interpreted as a second scalar,
// including when both results use the same register class.
func TestLocalShapeRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type small uint8
type wide int64
type flag bool

func inc[T ~uint8 | ~int64](v T, mode int)(x T) {
	x=v
	if mode&1!=0 {
		defer func(){if recover()!=nil{x++}else{x+=2}}()
	}
	if mode&2!=0 {panic(7)}
	return
}

func flip[T ~bool](v T, local bool)(x T) {
	x=v
	if local {defer func(){if recover()!=nil{x=!x}}()}
	panic(9)
}

func run(m int)(result int) {
	n:=5
	defer func(){if recover()!=nil{result=n}}()
	a:=inc(small(255),m)
	b:=inc(wide(-4),m)
	n=100+int(a)+int(b)
	return n
}

func check(b bool)(r bool) {
	defer func(){if recover()!=nil{r=false}}()
	return bool(flip(flag(false),b))
}

func discard(m int)(n int) {
	defer func(){if recover()!=nil{n=7}}()
	inc(uint8(1),m)
	return 9
}

func main(){
	for m:=range 4 {println(run(m))}
	println(check(true))
	println(check(false))
	println(discard(2))
	println(discard(3))
}
`)
	checkProfiles(t, dir, "351\n99\n5\n97\ntrue\nfalse\n7\n9\n")
}

func TestLocalShapeRecoveryReject(t *testing.T) {
	const decl = `package main
func inc[T ~int](x T, local bool)(r T) {
	if local {defer func(){if recover()!=nil{r=x+1}}()}
	panic(7)
}
func protected()(n int) {
	defer func(){if recover()!=nil{n=9}}()
	return inc(1,true)
}
`
	for _, tc := range []struct{ name, body string }{
		{"unprotected", `func main(){println(inc(1,false))}`},
		{"function value", `func invoke(){f:=inc[int];println(f(2,false))}
func main(){println(protected());invoke()}`},
		{"defer", `func main(){defer inc(1,false);println(protected())}`},
		{"dictionary capture", `func add[T ~int](v T)T{return v+1}
func run[T ~int](x T)(r T){
	defer func(){if recover()!=nil{r=add(x)}}()
	panic(1)
}
func main(){println(protected());println(run(1))}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", decl+tc.body)
			rejectProfiles(t, dir)
		})
	}
}

func TestImportedShapeRecoveryReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Inc[T ~int](v T)(x T){
	defer func(){if recover()!=nil{x++}}()
	x=v
	panic(1)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Inc(41))}`)
	rejectProfiles(t, dir)
}

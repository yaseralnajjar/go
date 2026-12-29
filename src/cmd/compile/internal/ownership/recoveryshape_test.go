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

func TestImportedShapeRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Inc[T ~int](v T)(x T){
	defer func(){if recover()!=nil{x++}}()
	x=v
	panic(1)
}
func Call(x int)int{return Inc(x)}
func Forward[T ~int](x T)T{return Inc(x)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){println(leaf.Inc(41),leaf.Call(12),leaf.Forward(99))}`)
	checkProfiles(t, dir, "42 13 100\n")
}

// The instantiating packages have separate recovery scopes. Propagating
// a fault must test the signal before the caller commits any results.
func TestImportedShapeUnwind(t *testing.T) {
	const leaf = `package leaf
//go:noinline
func Split[T ~int](n T)(T,T){
	if n<0 {panic(1)}
	return n/10,n%10
}
func Next[T ~int](v T,i int)T{a:=[1]T{v};return a[i]}
func Relay[T ~int](n T)(T,T){return Split(n)}
`
	for _, tc := range []struct{ name, body, want string }{
		{"two packages", `
func run(n int)(a,b int){
 a,b=8,9
 defer func(){recover()}()
 a,b=leaf.Split(n)
 return
}
func main(){
 a,b:=run(42);println(a,b)
 c,d:=bridge.Run(53);println(c,d)
 e,f:=run(-1);println(e,f)
 g,h:=bridge.Run(-1);println(g,h)
}`, "4 2\n5 3\n8 9\n6 7\n"},
		{"nested", `
func run(n int)(a,b int){
 defer func(){if recover()!=nil{a,b=1,2}}()
 return leaf.Relay(n)
}
func main(){a,b:=run(42);c,d:=run(-1);println(a,b);println(c,d)}`, "4 2\n1 2\n"},
		{"bounds", `
func run(i int)(r int){
 defer func(){if recover()!=nil{r++}}()
 r=11
 return leaf.Next(42,i)
}
func main(){println(run(-1),run(0),run(1))}`, "12 42 12\n"},
		{"unprotected", "func main(){_,_=leaf.Split(-1)}", ""},
		{"mixed", `
func protected()(a,b int){defer func(){recover()}();return leaf.Split(-1)}
func main(){_,_=protected();_,_=leaf.Split(-1)}`, ""},
		{"indirect", "func main(){defer func(){recover()}();f:=leaf.Split[int];_,_=f(-1)}", ""},
		{"before handler", "func main(){_,_=leaf.Split(-1);defer func(){recover()}()}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/l.go", leaf)
			imports := `import "example.org/check/leaf"`
			if tc.name == "two packages" {
				write(t, dir, "bridge/b.go", `package bridge
import "example.org/check/leaf"
func Run(n int)(a,b int){
 a,b=6,7
 defer func(){recover()}()
 a,b=leaf.Split(n)
 return
}`)
				imports += "\n" + `import "example.org/check/bridge"`
			}
			write(t, dir, "main.go", "package main\n"+imports+"\n"+tc.body)
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

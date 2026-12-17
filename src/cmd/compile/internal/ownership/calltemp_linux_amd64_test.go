// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestCallTempsLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", newLibrary)
	write(t, dir, "main.go", callTempSource+`
defer func(){if recover()!=nil{println("ok")}}()
for i:=range 4096{
 if leaf.Next(new(i))!=i+1||value(&leaf.Point{X:i,Y:1})!=i+1{return}
}
if leaf.Add(new(41),false)==42{leaf.Add(new(41),true)}
}`)
	checkNoAllocations(t, dir, []byte("ok\n"))
}

// The first invocation completes. The second fails either before
// producing the temporary or in its callee. Only the named owner may
// allocate, and it must be released on both paths.
func TestCallTempsUnwind(t *testing.T) {
	for _, tc := range []struct{ name, expr, want string }{
		{"divide", "read(new(*p/n))", "42"},
		{"remainder", "read(new(*p%n+21))", "42"},
		{"shift", "read(new(*p<<(n-1)))", "42"},
		{"index", "read(new(a[n-1]))", "42"},
		{"call", "read(new(leaf.Add(p,n==0)))", "44"},
		{"nested", "read(new(get(new(leaf.Add(p,n==0)))))", "44"},
		{"callee", "leaf.Add(new(*p),n==0)", "22"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(p *int)int{a,b:=p,p;return *a+*b}
func get(p *int)int{return *p}
func run(n int)int{
 p:=leaf.Cell(n+20)
 a:=[1]int{*p}
 _=a
 return `+tc.expr+`
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 x:=run(1)
 if x==`+tc.want+`{run(0)}
}`)
			checkReplacementLedger(t, dir, 8, []uint64{21, 20}, 1)
		})
	}
}

// Each completed step appends a digit to the live owner. Its value at
// release records the exact prefix executed before the failure. In
// particular, no later initializer may run on an exceptional edge.
func TestCallTempOrderRelease(t *testing.T) {
	for _, tc := range []struct {
		name, expr, result string
		normal, failed     uint64
	}{
		{"first", "sum(new(leaf.Step(p,1,fail)),new(leaf.Step(p,2,false)))", "11+112", 112, 11},
		{"second", "sum(new(leaf.Step(p,1,false)),new(leaf.Step(p,2,fail)))", "11+112", 112, 112},
		{"snapshot", "sum(new(*p),new(leaf.Step(p,2,fail)))", "1+12", 12, 12},
		{"read after", "sum(new(leaf.Step(p,1,fail)),new(*p))", "11+11", 11, 11},
		{"scalar first", "mix(leaf.Step(p,1,false),new(leaf.Step(p,2,fail)))", "11+112", 112, 112},
		{"scalar last", "reverse(new(leaf.Step(p,1,fail)),leaf.Step(p,2,false))", "11+112", 112, 11},
		{"late scalar failure", "reverse(new(*p),leaf.Step(p,2,fail))", "1+12", 12, 12},
		{"address", "sum(&n,new(leaf.Step(p,2,fail)))", "1+12", 12, 12},
		{"nested left", "sum(new(sum(new(leaf.Step(p,1,false)),new(leaf.Step(p,2,fail)))),new(leaf.Step(p,3,false)))", "11+112+1123", 1123, 112},
		{"nested right", "sum(new(leaf.Step(p,1,false)),new(sum(new(leaf.Step(p,2,fail)),new(leaf.Step(p,3,false)))))", "11+112+1123", 1123, 112},
		{"arithmetic first", "sum(new(*p/n),new(leaf.Step(p,2,false)))", "1+12", 12, 1},
		{"arithmetic last", "sum(new(leaf.Step(p,1,false)),new(*p/n))", "11+11", 11, 11},
		{"eager", "sum(new(leaf.Step(p,1,fail)+1),new(leaf.Step(p,2,false)))", "11+1+112", 112, 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", newLibrary+`
func Step(p *int,digit int,fail bool)int{
 *p=*p*10+digit
 if fail{panic(1)}
 return *p
}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(a,b *int)int{return *a+*b}
func mix(a int,b *int)int{return a+*b}
func reverse(a *int,b int)int{return *a+b}
func run(n int)int{
 p:=leaf.Cell(1)
 fail:=n==0
 _=fail
 return `+tc.expr+`
}
func main(){
 defer func(){if recover()!=nil{println("ok")}}()
 x:=run(1)
 if x==`+tc.result+`{run(0)}
}`)
			checkReplacementLedger(t, dir, 8, []uint64{tc.normal, tc.failed}, 1)
		})
	}
}

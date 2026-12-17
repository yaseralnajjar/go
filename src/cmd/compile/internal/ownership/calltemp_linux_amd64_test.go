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

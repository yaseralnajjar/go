// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A fault in any argument must prevent every effect of the call,
// including the first byte of a print. Compare both sides of each
// boundary, with several arguments faulting on the last input.
func TestArgumentFault(t *testing.T) {
	for _, tc := range []struct{ name, call string }{
		{"println", `println("value",a[i],42/d,7%d,1<<n,len(a[:h]))`},
		{"print", `print("value ",a[i]," ",42/d," ",7%d," ",1<<n," ",len(a[:h]),"\n")`},
		{"direct", `emit(a[i],42/d,7%d,1<<n,len(a[:h]))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func emit(v,q,r,s,l int){println("value",v,q,r,s,l)}
func run(i int8,d int,n int16,h uint64){
 a:=make([]int,2)
 a[1]=37
 defer func(){if recover()!=nil{println("caught")}}()
 `+tc.call+`
}
func main(){
 run(1,2,3,2)
 run(0,-2,64,1)
 run(-1,2,0,1)
 run(2,2,0,1)
 run(1,0,0,1)
 run(1,2,-1,1)
 run(1,2,3,^uint64(0))
 run(-1,0,-1,3)
}`)
			checkProfiles(t, dir, "value 37 21 1 8 2\nvalue 0 -21 1 0 1\ncaught\ncaught\ncaught\ncaught\ncaught\ncaught\n")
		})
	}
}

// The argument can fail before entry. The callee can also signal an
// independent failure after observing its argument.
func TestArgumentFaultPropagation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Show(i int){println("entered",i);if i<0{panic(1)}}
func Relay(i int){Show(42/i)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int){
 defer func(){if recover()!=nil{println("caught")}}()
 leaf.Relay(i)
 println("done")
}
func main(){run(0);run(-2);run(1)}`)
	checkProfiles(t, dir, "caught\nentered -21\ncaught\nentered 42\ndone\n")
}

// A fault between insertion and deletion can leave an address in
// the caller's map. This must be caught before building the executable.
func TestArgumentFaultRetention(t *testing.T) {
	for _, tc := range []struct{ name, call string }{
		{"print", "println(1/z)"},
		{"direct", "show(1/z)"},
		{"slice", "a:=make([]int,1);println(cap(a[:z+2]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func show(i int){println(i)}
func run(m map[*int]int,z int){
 p:=new(int)
 m[p]=42
 `+tc.call+`
 delete(m,p)
}
func main(){
 m:=make(map[*int]int)
 defer func(){if recover()!=nil{println("caught")}}()
 run(m,0)
}`)
			rejectProfilesWith(t, dir, "must outlive its map")
		})
	}
}

func TestAppendArgumentFault(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(i,j,d int) {
	p:=[]byte{'x','y'}
	q:=make([]byte,0)
	q=append(q,'!')
	defer func(){if recover()!=nil{println("recovered")}}()
	q=append(q,p[i],p[j],byte(42/d))
	if len(q)==4&&q[0]=='!'&&q[1]=='x'&&q[2]=='y'&&q[3]==21{println("ok")}
}
func main(){run(-1,1,2);run(0,1,2);run(0,2,2);run(0,1,0);run(-1,2,0)}`)
	checkProfiles(t, dir, "recovered\nok\nrecovered\nrecovered\nrecovered\n")
}

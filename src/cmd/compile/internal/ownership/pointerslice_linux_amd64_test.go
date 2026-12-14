// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Each payload has its own mapping. Both growth and cancellation must
// preserve exactly one release per payload, in reverse insertion order.
func TestPointerSliceRelease(t *testing.T) {
	const declarations = `package main
type page [2048]int
//go:noinline
func makePage(i int)*page{p:=new(page);p[0]=i;return p}
`
	const buildList = `var a []*page
	for i:=range 5{p:=makePage(i);a=append(a,p)}
	`
	for _, tc := range []struct{ name, body, want string }{
		{"replace", `func main(){
	var a []*page
	p:=makePage(1)
	a=append(a,p)
	q:=makePage(2)
	a[0]=q
	a[0]=makePage(a[0][0]+1)
	if a[0][0]==3{println("pass")}
}`, "1 2 -1 3 -2 write -3"},
		{"failed replacement", `func fail(x int)*page{
	p:=makePage(x)
	if x!=0{panic(1)}
	return p
}
func run(){
	var a []*page
	p:=makePage(1)
	a=append(a,p)
	a[0]=fail(a[0][0])
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	run()
}`, "1 2 -2 -1 write"},
		{"normal", `func main(){` + buildList + `if len(a)==5&&a[4][0]==4{println("pass")}}`, "1 2 3 4 5 write -5 -4 -3 -2 -1"},
		{"early", `func run()int{` + buildList + `for i,p:=range a{if i==3{return p[0]}};return -1}
func main(){if run()==3{println("pass")}}`, "1 2 3 4 5 -5 -4 -3 -2 -1 write"},
		{"partial", `func run()(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	var a []*page
	for i:=range 5{p:=makePage(i);if i==2{panic(1)};a=append(a,p)}
	return false}
func main(){if run(){println("pass")}}`, "1 2 3 -3 -2 -1 write"},
		{"worker", `func run(c chan int){` + buildList + `c<-len(a);<-c}
func main(){c:=make(chan int);go run(c);if <-c==5{println("pass")}}`, "A B 1 2 3 4 5 write -5 -4 -3 -2 -1 -B -A"},
		{"loop", `func main(){
	for i:=range 2{
		var a []*page
		p:=makePage(i)
		a=append(a,p)
		if i==0{continue}
		q:=makePage(3)
		a=append(a,q)
		break
	}
	println("pass")
}`, "1 -1 2 3 -3 -2 write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", declarations+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want)
			}
		})
	}
}

// The first 1024 payloads fit in static cells. The rest require three
// groups of 16 pages. The pointer array itself fits inside the page pool.
// Require exactly three mappings and a matching munmap at each address.
func TestPointerSliceOverflow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main() {
	var s []*int
	for i:=range 3300{
		p:=new(int)
		*p=i
		s=append(s,p)
	}
	for i,x:=range s{if *x!=i{return}}
	println("pass")
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 write -3 -2 -1", 65536, 65536, 65536)
	}
}

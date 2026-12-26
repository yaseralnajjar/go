// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// A borrow adds no cleanup. A move transfers cleanup to the new
// binding even when its source is subsequently reinitialized.
func TestBorrowDeclsRelease(t *testing.T) {
	const helpers = `package main
 type page struct{value int; pad [2047]uint64}
 func makePage(i int)*page{p:=new(page);p.value=i;return p}
`
	for _, tc := range []struct{ name, src, want string }{
		{"return", `func run()int{
 x:=makePage(40);y:=makePage(2)
 a,b:=x,y;a.value+=b.value
 if x.value==42{return x.value}
 return y.value
 }
 func main(){if run()==42{println("pass")}}`, "1 2 -2 -1 write"},
		{"move", `func main(){
 x:=makePage(40);a,v:=x,2;x=makePage(v)
 if a.value+x.value==42{println("pass")}
 }`, "1 2 write -1 -2"},
		{"unwind", `func run(){
 x:=makePage(40);y:=makePage(2)
 a,b:=x,y;a.value+=b.value
 if x.value==42&&y.value==2{panic(1)}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 -2 -1 write"},
		{"cancel", `func wait(c chan int){
 x:=makePage(40);y:=makePage(2)
 a,b:=x,y;a.value+=b.value
 c<-x.value;c<-y.value
 }
 func main(){c:=make(chan int);go wait(c);if <-c==42{println("pass")}}`, "A B 1 2 -1 write -2 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", helpers+tc.src)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, 16384, 16384)
			}
		})
	}
}

// Both copies borrow the same page. The owner survives the last
// copy even when control returns through a recovery handler.
func TestSharedCopiesRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
 type page struct{value int; pad [2047]uint64}
 func makePage(i int)*page{p:=new(page);p.value=i;return p}
 func run(fail bool)int{
 p:=makePage(21)
 a,b:=p,p
 if fail&&a.value==b.value{panic(1)}
 return a.value+b.value
 }
 func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(false)==42{run(true)}
 }`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 2 -2 write", 16384, 16384)
	}
}

// Both headers have at least 131073 elements. The copied selector
// keeps both possible allocations live, without creating a third one.
func TestIndependentDeclsRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(fail bool) int {
 a,b:=make([]byte,131073),make([]byte,147457)
 p:=a
 if fail{p=b}
 q:=p
 r:=q
 r[131072]=42
 if fail && r[131072]==42 {panic(1)}
 return int(a[131072])+int(b[131072])
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(false)==42{run(true)}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 write", 131073, 147457, 131073, 147457)
	}
}

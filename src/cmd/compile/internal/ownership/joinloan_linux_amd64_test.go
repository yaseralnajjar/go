// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Both original owners must survive a change of selection. The
// borrowed slot has no separate allocation or cleanup on any exit.
func TestJoinedLoanRelease(t *testing.T) {
	const helpers = `package main
 type page struct{value int; pad [2047]uint64}
 func makePage(i int)*page{p:=new(page);p.value=i;return p}
`
	for _, tc := range []struct{ name, src, want string }{
		{"loop", `func main(){
 a:=makePage(1);b:=makePage(2);q:=a
 for i:=range 8{if i%2==0{q=b}else{q=a};q.value++}
 if a.value==5&&b.value==6{println("pass")}
 }`, "1 2 write -2 -1"},
		{"replace", `func run(first bool){
 var s []*page
 s=append(s,makePage(1))
 s=append(s,makePage(2))
 q:=s[0]
 if !first{q=s[1]}
 s=append(s,makePage(3))
 q.value++
 q=s[2]
 s[1]=makePage(4)
 if q.value==3 && s[0].value==1 && s[1].value==4 {panic(1)}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run(false)}`, "1 2 3 4 -2 -3 -4 -1 write"},
		{"panic", `func run(flag bool){
 a:=makePage(1);b:=makePage(2);q:=a
 if flag{q=b}
 if q.value==2{panic(1)}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run(true)}`, "1 2 -2 -1 write"},
		{"cancel", `func wait(c chan int){
 a:=makePage(1);b:=makePage(2);q:=a
 if b.value>0{q=b}
 c<-q.value
 c<-q.value
 }
 func main(){c:=make(chan int);go wait(c);v:=<-c;if v==2{println("pass")}}`, "A B 1 2 write -2 -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", helpers+tc.src)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				sizes := []int{16384, 16384}
				if tc.name == "replace" {
					sizes = append(sizes, 16384, 16384)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, sizes...)
			}
		})
	}
}

// The selector has no drop of its own. Both allocations belong to
// the caller even if control leaves the selecting frame by panic.
func TestJoinedSliceRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func use(a,b []byte,first bool)int{
 var s []byte
 if first{s=a}else{s=b}
 if len(s)>0{s[0]=42}
 if !first{panic(1)}
 return len(s)
}
func run(first bool)bool{
 a:=make([]byte,65537)
 b:=make([]byte,81921)
 n:=use(a,b,first)
 return n==len(a)&&a[0]==42&&b[0]==0
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(true){run(false)}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 write", 65537, 81921, 65537, 81921)
	}
}

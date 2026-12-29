// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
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
		{"guarded panic", `func run(right bool){
 a:=makePage(1);b:=makePage(2)
 p:=a;if right{p=b}
 if right{a.value++}else{b.value++}
 if p.value==2{panic(1)}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run(true)}`, "1 2 -2 -1 write"},
		{"guarded cancellation", `func wait(c chan int,right bool){
 a:=makePage(1);b:=makePage(2)
 p:=a;if right{p=b}
 if right{a.value++}else{b.value++}
 c<-p.value;c<-p.value
 }
 func main(){c:=make(chan int);go wait(c,false);if <-c==1{println("pass")}}`, "A B 1 2 write -2 -1 -B -A"},
		{"copied panic", `func run(flag bool){
 a:=makePage(1);b:=makePage(2)
 p:=a;if flag{p=b};q:=p;r:=q
 if r.value==2{panic(1)}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run(true)}`, "1 2 -2 -1 write"},
		{"copied cancellation", `func wait(c chan int){
 a:=makePage(1);b:=makePage(2)
 p:=a;if b.value>0{p=b};q:=p;r:=q
 c<-r.value;c<-r.value
 }
 func main(){c:=make(chan int);go wait(c);if <-c==2{println("pass")}}`, "A B 1 2 write -2 -1 -B -A"},
		{"per iteration", `func main(){
 sum:=0
 for i:=range 2{
  a:=makePage(1);b:=makePage(2)
  q:=a;if i==1{q=b};sum+=q.value
  if i==0{continue}
  break
 }
 if sum==3{println("pass")}
 }`, "1 2 -2 -1 3 4 -4 -3 write"},
		{"unwind iteration", `func run(){
 for i:=range 2{
  a:=makePage(1);b:=makePage(2)
  if i>0{q:=a;if i==1{q=b};if q.value==2{panic(1)}}
 }
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 -2 -1 3 4 -4 -3 write"},
		{"cancel iteration", `func wait(c chan int){
 for i:=range 2{
  a:=makePage(1);b:=makePage(2)
  p:=a;if i==0{p=b}
  c<-p.value;c<-p.value
 }
 }
 func main(){c:=make(chan int);go wait(c);if <-c==2{println("pass")}}`, "A B 1 2 write -2 -1 -B -A"},
		{"iteration", `func main(){
 a:=makePage(1);b:=makePage(2)
 for i:=range 1024{p:=a;if i%2==0{p=b};p.value++}
 if a.value==513&&b.value==514{println("pass")}
 }`, "1 2 write -2 -1"},
		{"nested panic", `func run(){
 a:=makePage(1);b:=makePage(2)
 for i:=range 64{var p *page;if i%2==0{p=a}else{p=b};if p.value==2{panic(1)}}
 }
 func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 -2 -1 write"},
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
				if tc.name == "replace" || tc.name == "per iteration" || tc.name == "unwind iteration" {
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
 if first{s=b}else{s=a}
 if len(s)>0{s[0]++}
 if first{s=a}else{s=b}
 if len(s)>0{s[0]=42}
 if !first{panic(1)}
 return len(s)
}
func run(first bool)bool{
 a:=make([]byte,131073)
 b:=make([]byte,147457)
 n:=use(a,b,first)
 return n==len(a)&&a[0]==42&&b[0]==1
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(true){run(false)}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 write", 131073, 147457, 131073, 147457)
	}
}

// Compare release accounting for a pooled source with the kernel
// mapping order when both sources exceed the page pool's span limit.
func TestJoinedWindowRelease(t *testing.T) {
	dir := setup(t)
	const program = `package main
func read(n int) bool {
	a:=make([]byte,131073)
	b:=make([]byte,65537)
	var p []byte
	if n>0 {p=a[1:5:6]}else if n<0{p=b[:3]}
	q:=p
	if len(q)>0{q[0]=42}
	if n < 0 {return b[0]==42}
	if n > 0 {return a[1]==42}
	return q==nil
}
func main(){if read(-1)&&read(0)&&read(1){println("pass")}}`

	write(t, dir, "main.go", program)
	checkLedgerProfiles(t, dir, func(input io.Reader) error {
		stats, err := readLedger(input, "pass\n", func(generation, uint64) {})
		if err != nil {
			return err
		}
		if stats.acquired != 6 || stats.released != 6 || stats.peakObjects != 2 || stats.peakBytes != 131073+65537 {
			return fmt.Errorf("joined windows: %+v", stats)
		}
		return nil
	})

	write(t, dir, "main.go", strings.Replace(program, "65537", "147457", 1))
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 -2 -1 3 4 -4 -3 5 6 -6 -5 write", 131073, 147457, 131073, 147457, 131073, 147457)
	}
}

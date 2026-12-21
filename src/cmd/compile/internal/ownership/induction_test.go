// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestLoopIndices(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func fill(s []int){
	for i:=0;i<len(s);i++ {s[i]=i+1}
}
func value(s []int)int{
	n:=0
	for i:=len(s)-1;i>=0;i-- {n=n*10+s[i]}
	return n
}
func main(){
	var a []int
	for i:=range 10{
		slices.Reverse(a)
		if i==0&&value(a)!=0{return}
		a=append(a,i)
		fill(a)
		slices.Reverse(a)
		if i==4&&value(a)!=12345{return}
		if i==5&&value(a)!=123456{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// A loop that differs at any point in its induction argument must
// retain the ordinary bounds check. Exercise the unoptimized backend
// so SSA cannot discharge a check independently.
func TestInvalidInduction(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"adjacent zero", "for i:=len(s)-1;i>=0;i--{_=s[i-1]}"},
		{"adjacent offset", "for i:=len(s)-1;i>0;i--{_=s[i-2]}"},
		{"adjacent sibling", "for i:=len(t)-1;i>0;i--{_=s[i-1]}"},
		{"adjacent reset", "for i:=len(s)-1;i>0;i--{i=0;_=s[i-1]}"},
		{"adjacent alias", "for i:=len(s)-1;i>0;i--{inc(&i);_=s[i]}"},
		{"adjacent shrink", "for i:=len(s)-1;i>0;i--{s=s[:0];_=s[i-1]}"},
		{"adjacent stride", "for i:=len(s)-1;i>0;i++{_=s[i-1]}"},
		{"adjacent branch", "for i:=len(s)-1;i>=0;i--{if i>0{_=s[i-1]};_=s[i-1]}"},
		{"scan negative", "i:=-1;for ;i<len(s);i++{_=s[i]}"},
		{"scan stride", "var i int;for ;i<len(s);i+=2{_=s[i]}"},
		{"scan reset", "var i int;for ;i<len(s);i++{i=-1;_=s[i:]}"},
		{"scan alias", "i:=0;for ;i<len(s);i++{inc(&i);_=s[i]}"},
		{"scan gap", "i:=0;if len(s)>0{i=-1};for ;i<len(s);i++{_=s[i]}"},
		{"scan sibling", "var i int;for ;i<len(t);i++{_=s[i]}"},
		{"scan fallthrough", "var i int;for ;i<len(s);i++{_=s[i]};_=s[i]"},
		{"scan changed length", "n:=len(s);n++;var i int;for ;i<n;i++{_=s[i]}"},
		{"scan one past", "var i int;for ;i<=len(s);i++{_=s[i]}"},
		{"scan continue", "var i int;for ;i<len(s);i++{if i==0{i=-2;continue};_=s[i]}"},
		{"negative", "for i:=-1;i<len(s);i++{_=s[i]}"},
		{"one past", "for i:=0;i<=len(s);i++{_=s[i]}"},
		{"mismatched header", "for i:=0;i<len(s);i++{_=t[i]}"},
		{"wrong step", "for i:=0;i<len(s);i--{_=s[i]}"},
		{"changed in body", "for i:=0;i<len(s);i++{i++;_=s[i]}"},
		{"assigned in body", "for i:=0;i<len(s);i++{_,i=0,len(s);_=s[i]}"},
		{"changed by call", "for i:=0;i<len(s);i++{inc(&i);_=s[i]}"},
		{"changed by closure", "for i:=0;i<len(s);i++{func(){i++}();_=s[i]}"},
		{"changed by range", "for i:=0;i<len(s);i++{for i=range 4{};_=s[i]}"},
		{"changed on continue", "for i:=0;i<len(s);i++{if i==0{i=-2;continue};_=s[i]}"},
		{"shortened", "a:=make([]int,1);for i:=0;i<len(a);i++{a=a[:0];_=a[i]}"},
		{"reverse start", "for i:=len(s);i>=0;i--{_=s[i]}"},
		{"reverse test", "for i:=len(s)-1;i>=-1;i--{_=s[i]}"},
		{"swapped update", "for i,j:=0,len(s)-1;i<j;i,j=j+1,i-1{_=s[i];_=s[j]}"},
		{"wrong endpoint", "for i,j:=0,len(t)-1;i<j;i,j=i+1,j-1{_=s[i];_=s[j]}"},
		{"modified endpoint", "for i,j:=0,len(s)-1;i<j;i,j=i+1,j-1{j++;_=s[i];_=s[j]}"},
		{"paired address", "for i,j:=0,len(s)-1;i<j;i,j=i+1,j-1{inc(&j);_=s[j]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
//go:noinline
func f(s,t []int){`+tc.loop+`}
func main(){s:=make([]int,2);t:=make([]int,3);f(s,t)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("missing rejection: %v %s", err, out)
			}
		})
	}
}

// A loop can stay in bounds and still fail to make progress. All
// functions on a worker path must be checked, even with no indexing.
func TestWorkerInduction(t *testing.T) {
	for _, init := range []string{"for i:=0;", "var i int;for ;"} {
		t.Run(init, func(t *testing.T) {
			checkWorkerInduction(t, init)
		})
	}
}

func checkWorkerInduction(t *testing.T, init string) {
	for _, update := range []string{"i--", "dec(&i)", "i,_=i-1,0", "func(){i--}()", "for i=range 2{};i=-1"} {
		t.Run(update, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func dec(p *int){*p--}
//go:noinline
func scan(s []int)int{
	n:=0
	`+init+`i<len(s);i++{n++;`+update+`}
	return n
}
func worker(c chan int){var a [2]int;c<-scan(a[:])}
func main(){c:=make(chan int);go worker(c);_= <-c}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches potentially unbounded function main.scan") {
					t.Fatalf("%v: expected unbounded worker: %v %s", flags, err, out)
				}
			}
		})
	}
}

// A zero declaration and a nonzero assignment can each establish the
// starting bound. Only the condition relates that value to this slice.
func TestScanIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func scan(b []byte)int{
	end:=len(b)
	var i int
	for ;i<end;i++{
		if b[i]==0 {continue}
		if b[i]==255{return len(b[i:])}
	}
	i=1
	for ;i<len(b);i++{if b[i]==3 {break}}
	return i
}
func main(){
	var b []byte
	if scan(b)!=1||scan([]byte{0,0,255,7})!=2||scan([]byte{3,2,1,3,1})!=3{return}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrivateSliceInduction(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	var s []*int
	var t []int
	for i:=range 1025{
		p:=new(i)
		s=append(s,p)
		t=append(t,i)
	}
	for i:=0;i<len(s);i++{*s[i]++}
	for i:=len(t)-1;i>=0;i--{t[i]++}
	sum:=0
	for i:=len(s)-1;i>=0;i--{sum+=*s[i]}
	for i:=0;i<len(t);i++{sum-=t[i]}
	s=s[:0]
	t=t[:0]
	if sum==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestPrivateSliceInductionReject(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"shortened", `for i:=0;i<len(s);i++{s=s[:0];_=*s[i]}`},
		{"nested", `for i:=len(s)-1;i>=0;i--{if i==0{s=s[:0]};_=*s[i]}`},
		{"changed counter", `for i:=len(s)-1;i>=0;i--{i++;_=*s[i]}`},
		{"saved length", `n:=len(s);s=s[:0];for i:=n-1;i>=0;i--{_=*s[i]}`},
		{"borrow", `for i:=len(s)-1;i>=0;i--{p:=s[i];s[i]=new(int);_=*p}`},
		{"post", `for i:=len(s)-1;i>=0;i++{_=*s[i]}`},
		{"paired", `for i,j:=0,len(s)-1;i<j;i,j=i+1,j-1{s=s[:0];_=*s[j]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func main(){
	var s []*int
	for range 2{s=append(s,new(int))}
	`+tc.loop+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestWorkerCounters(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Up(n uint8)int{
 k:=0
 for i:=uint8(0);i<n;i++{if i%2==0{continue};k++}
 return k
}
func Down(n int)int{
 k:=0
 for ;n>0;n--{k++}
 return k
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type Index int8
func worker(out chan int, n int){
 k:=leaf.Up(255)+leaf.Down(n)
 for i:=Index(-128);i<=124;i+=3{k++}
 for i:=uint64(1<<64-1);i>1<<64-10;i=i-3{k++}
 for i:=int8(127);i>=-125;i-=3{k++}
 for i:=uint8(0);i<253;i+=3{k++}
 for i:=0;i<n;i++{n--;k++}
 out<-k
}
func main(){
 out:=make(chan int)
 go worker(out,8)
 println(<-out)
}`)
	checkProfiles(t, dir, "397\n")
}

// Keep the induction check independent of the poll inserted at worker
// entries. A helper has no implicit scheduler cancellation edge.
func TestWorkerCounterReject(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"unsigned wrap", "for i:=uint8(0);i<=255;i++{}"},
		{"signed wrap", "for i:=int8(0);i>=-128;i--{}"},
		{"wide wrap", "for i:=uint64(0);i<1<<64-1;i+=2{}"},
		{"narrow stride", "for i:=uint8(0);i<254;i+=3{}"},
		{"negative stride", "for i:=0;i<10;i+=-1{}"},
		{"backwards", "for i:=0;i<10;i--{}"},
		{"address", "for i:=0;i<10;i++{dec(&i)}"},
		{"saved address", "i:=0;p:=&i;for ;i<10;i++{*p=0}"},
		{"write", "for i:=0;i<10;i++{i=0}"},
		{"continue", "for i:=0;i<10;i++{i--;continue}"},
		{"parallel write", "for i:=0;i<10;i++{i,_=0,i}"},
		{"changing limit", "for i:=uint8(0);i<n;i+=2{}"},
		{"range write", "for i:=0;i<10;i++{for i=range 2{}}"},
		{"scan reset", "s:=make([]int,4);for i:=int(n);i<len(s);i++{if i>0{i=0}}"},
		{"scan continue", "s:=make([]int,4);for i:=int(n);i<len(s);i++{if i>0{i=0;if n!=0{continue};return}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func dec(p *int){*p--}
func count(n uint8){`+tc.loop+`}
func work(c chan int,n uint8){count(n);c<-1}
func main(){c:=make(chan int);go work(c,255);<-c}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches potentially unbounded function") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected progress rejection %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestRangePrevious(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
 a:=make([]int,67,72)
 b:=make([]int,67)
 for i:=range a{
  if i==0||uint64(1)>>(i-1)==1{continue}
  b[i]=1<<(i-1)
 }
 if b[0]==0&&b[1]==0&&b[2]==2&&b[63]==1<<62&&b[64]==-1<<63&&b[65]==0&&b[66]==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestRangePreviousReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"first", "for i:=range a{println(1<<(i-1))}"},
		{"wrongEdge", "for i:=range a{if i==0{println(1<<(i-1))}}"},
		{"reassign", "for i:=range a{if i!=0{i=0;println(1<<(i-1))}}"},
		{"minusTwo", "for i:=range a{if i!=0{println(1<<(i-2))}}"},
		{"wrongVariable", "for i:=range a{for j:=range b{if i!=0{println(1<<(j-1))}}}"},
		{"sameCapacity", "for i:=range a{b[i]=1}"},
		{"appended", "a=append(a,1);for i:=range a{a[i]=1;b[i]=1}"},
		{"changedKey", "for i:=range b{i=9;a[i]=1}"},
		{"shorter", "a=a[:1];for i:=range b{a[i]=1}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func main(){a:=make([]int,4,7);b:=make([]int,3,7);_=len(a);_=len(b);`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

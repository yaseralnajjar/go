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
		{"prefix changed", "n:=len(t);if n>len(s){return};n++;for i:=0;i<n;i++{_=s[i]}"},
		{"prefix wrong slice", "n:=len(t);if n>len(t){return};for i:=0;i<n;i++{_=s[i]}"},
		{"prefix shortened", "n:=len(t);if n>len(s){return};s=s[:0];for i:=0;i<n;i++{_=s[i]}"},
		{"prefix reset", "n:=len(t);if n>len(s){return};for i:=0;i<n;i++{i=n;_=s[i]}"},
		{"prefix nonstrict", "n:=len(t);if n>len(s){return};for i:=0;i<=n;i++{_=s[i]}"},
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
		{"step unchecked", "for i:=0;i<len(s);i++{i++;_=s[i]}"},
		{"step double", "for i:=0;i<len(s);i++{if i+1<len(s){i++;i++;_=s[i]}}"},
		{"step wrong length", "for i:=0;i<len(s);i++{if i+1<len(t){i++;_=s[i]}}"},
		{"step branch", "for i:=0;i<len(s);i++{if i+1<len(s)||s[0]==0{i++;_=s[i]}}"},
		{"step width", "for i:=0;i<len(s);i++{if i+1<len(s){i+=2;_=s[i]}}"},
		{"step repeated", "for i:=0;i<len(s);i++{if i+1<len(s){for range 2{i++};_=s[i]}}"},
		{"step after shrink", "for i:=0;i<len(s);i++{if i+1<len(s){s=s[:0];i++;_=s[i]}}"},
		{"step stale lookahead", "for i:=0;i<len(s);i++{if i+1<len(s){i++;_=s[i+1]}}"},
		{"step guard exit", "for i:=0;i<len(s);i++{if i+1<len(s){continue};i++;_=s[i]}"},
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
			checkPolledHelper(t, dir)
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

// Each edge into the post statement must rule out overflow. The
// guards need not use the same bound, or even the same comparison.
func TestWorkerCounterGuards(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Count(n uint8) int {
 k:=0
 s:=make([]byte,7)
 for i:=0;i<len(s);i+=2{if len(s)>6{s=s[:6]};k++}
 for i:=13;i>=len(s);i-=3{k++}
 for i:=0;i<2*min(cap(s),5);i+=3{k++}
 for i:=uint8(0); ;i+=2 {
  if i%4==0 {
   if i>250 {break}
   k++
   continue
  }
  if !(253>=i) {break}
  k++
 }
 for i:=int8(12); ;i-=3 {
  if i < -125 || n==0 {break}
  k++
 }
 for i:=uint8(0); n>i && n!=0; i++ {k++}
 i:=10
 for ;n!=0;i-- {
  if 2==i {return k}
  k++
 }
 return k
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func work(c chan int,n uint8){c<-leaf.Count(n)}
func main(){c:=make(chan int);go work(c,19);println(<-c)}`)
	const want = "209\n"
	compareOutputs(t, dir, want)
	checkLoopPoll(t, dir, false)
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	checkLoopPoll(t, dir, false)
}

// These loops require a poll even though they resemble finite counters.
func TestWorkerCounterPoll(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"guard bypass", "for i:=uint8(0);;i++{if i==n{continue};if i>=255{return}}"},
		{"short circuit", "for i:=uint8(0);i<n || n==255;i++{}"},
		{"guard wrap", "for i:=uint8(0);;i+=2{if 254<i{return}}"},
		{"sentinel skipped", "for i:=uint8(0);;i+=2{if i==5{return}}"},
		{"sentinel behind", "for i:=9;;i++{if i==8{return}}"},
		{"sentinel reset", "i:=1;i=12;for ;i!=10;i++{}"},
		{"sentinel paths", "for i:=1;;i++{if i%2==0{if i==3{return};continue};if i==4{return}}"},
		{"sentinel alias", "i:=1;p:=&i;for ;i!=10;i++{*p=0}"},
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
		{"length overflow", "s:=make([]byte,4);for i:=1;i<len(s);i+=1<<63-1{}"},
		{"unchecked product", "s:=make([]byte,4);for i:=0;i<len(s)*(1<<40);i+=2{}"},
		{"negative floor", "for i:=-2;i>=min(-2,int(n));i-=1<<63-1{}"},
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
			checkPolledHelper(t, dir)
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

func TestGuardedScan(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func sum(s []int)int{
 total:=0
 for i:=0;i<len(s);i++{
  if i<len(s)-2{
   total+=s[i]+s[i+1]+s[i+2]
   i+=2
   continue
  }
  total+=s[i]
  if i+1>=len(s){break}
  i++
  total+=s[i]
 }
 return total
}
func main(){
 var s []int
 for i:=range 1025{
  if sum(s)!=i*(i+1)/2{return}
  s=append(s,i+1)
 }
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestCounterIntervals(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func bits() int {
	n:=0
	for i:=0;i<6;i+=2 {n|=1<<i}
	for i:=int8(5);i>=0;i-=2 {n|=1<<i}
	return n
}
func scan() int {
	b:=[]int{1,2,3,4,5}
	sum:=0
	for i:=4;0<=i;i-=2 {sum+=b[i]}
	return sum
}
func main(){println(bits(),scan())}`)
	checkProfiles(t, dir, "63 9\n")
}

func TestCounterIntervalFault(t *testing.T) {
	for _, tc := range []struct{ name, loop string }{
		{"wrapped step", "for i:=int8(126);i<=127;i+=2 {r+=1<<i;if i<0{return 0}}"},
		{"body write", "for i:=0;i<3;i++ {i=-1;r+=1<<i;return 0}"},
		{"alias", "for i:=0;i<3;i++ {reset(&i);r+=1<<i;return 0}"},
		{"past last", "for i:=3;i>=-1;i-- {r+=1<<i}"},
		{"after loop", "i:=1;for ;i>=0;i-- {r+=1<<i};r+=1<<i"},
		{"narrow product", "for i:=int8(7);i<10;i++ {r+=1<<(i*16)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func reset(p *int){*p=-1}
func run()(r int){
	defer func(){if recover()!=nil{r=-1}}()
	`+tc.loop+`
	return 0
}
func main(){println(run())}`)
			checkProfiles(t, dir, "-1\n")
		})
	}
}

func TestInductionPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func sum(a,b []int,limit int)int{
 n:=limit
 if n>len(a)||n>len(b){return -1}
 total:=0
 for i:=0;i<n;i++{total+=a[i]+b[i]}
 return total
}
func main(){
 a:=[]int{1,2,3}
 b:=[]int{8,7}
 println(sum(a,b,2),sum(a,b,3),sum(a,b,-1<<63))
}`)
	checkProfiles(t, dir, "18 -1 0\n")
}

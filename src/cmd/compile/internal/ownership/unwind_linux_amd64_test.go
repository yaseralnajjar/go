// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Each allocation gets a separate mapping. The innermost defer borrows
// the third mapping before release. Recovery runs with the first still live.
func TestUnwindLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page) { if p[0]!=3 {println("bad")} }
func raise(v int) {
	p:=leaf.New(v)
	defer check(p)
	panic(p[0])
}
func relay(v int) {
	p:=leaf.New(v)
	raise(p[0]+1)
	println("unreachable")
}
func main() {
	p:=leaf.New(1)
	defer func(){if recover()!=nil{println("pass")}}()
	relay(p[0]+1)
	println("unreachable")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 3 -3 -2 write -1")
}

// A worker can unwind after a send. The channel transfer stays committed.
// The helper and worker must release their own pages, leaving main's page
// live until the receive completes.
func TestWorkerUnwind(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func raise(n int){
	p:=leaf.New(n)
	panic(p[0])
}
func worker(c chan<- *leaf.Page) {
	p:=leaf.New(1)
	defer func(){if recover()!=nil{println("pass")}}()
	q:=leaf.New(2)
	c<-q
	raise(p[0]+2)
	println("bad")
}
func main(){
	c:=make(chan *leaf.Page)
	go worker(c)
	v:=<-c
	if v[0]!=2{println("bad")}
}`)
	checkUnwindTrace(t, dir, "A B 1 2 3 -3 write -1 -B -2 -A")
}

func TestUnwindMovedOwner(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func fail(n int){if n==3{panic(n)}}
func relay(){
	p:=leaf.New(1)
	if p[0]==1{
		q:=p
		r:=leaf.New(2)
		fail(q[0]+r[0])
	}
	println("bad")
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	relay()
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 -2 -1 write")
}

func checkUnwindTrace(t *testing.T, dir, events string) {
	t.Helper()
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), events)
	}
}

// Recovery in main can bypass either a private receive or a rendezvous
// with a parked worker. The queue or the worker must still drop the page.
func TestUnwindBeforeReceive(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"private", "c:=make(chan *leaf.Page,1);p:=leaf.New(1);c<-p", "1 write -1"},
		{"worker", "c:=make(chan *leaf.Page);go echo(c);p:=leaf.New(1);c<-p", "A 1 B write -1 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func echo(c chan *leaf.Page){p:=<-c;c<-p}
func fail(){panic(1)}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	`+tc.body+`
	fail()
	q:=<-c
	if q[0]==1{println("bad")}
}`)
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// The first helper returns a scalar and releases its page. A fault in
// the next helper must release its page without running the last helper
// or committing any destination. The caller has already copied its
// initial scalar out of the first page and released that page.
func TestUnwindParallelCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func part(i int)int{
 p:=leaf.New(i)
 if i==2{panic(i)}
 return p[0]
}
func main(){
 p:=leaf.New(4)
 x,y:=p[0],5
 defer func(){if recover()!=nil{if x==4&&y==5{println("pass")}}}()
 x,y,_=part(1),part(2),part(3)
 println("unreachable")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 -2 3 -3 write")
}

// Roll back only fresh inputs. A scalar has no drop and an input name
// remains owned by its entry slot until every operand has succeeded.
func TestMixedRollback(t *testing.T) {
	for _, tc := range []struct{ name, stmt, want string }{
		{"logical before acquisitions", "i:=0;b,p,q:=i==0&&fail(1)>0,leaf.New(3),leaf.New(4);_=b", "1 2 write -2 -1"},
		{"logical between acquisitions", "i:=0;p,b,q:=leaf.New(3),i!=0||fail(1)>0,leaf.New(4);_=b", "1 2 3 -3 write -2 -1"},
		{"logical after acquisitions", "i:=0;p,q,b:=leaf.New(3),leaf.New(4),i==0&&42/i>0;_=b", "1 2 3 4 -4 -3 write -2 -1"},
		{"logical skips failure", "i:=0;p,b,q:=leaf.New(3),i==0||fail(1)>0,leaf.New(4);if b{panic(1)}", "1 2 3 4 -1 -2 write -4 -3"},
		{"logical before late division", "i:=0;p,b,m:=leaf.New(3),i==0||fail(1)>0,42/i;_=b;_=m", "1 2 3 -1 write -2 -3"},
		{"logical nested failure", "i:=0;p,b,q:=leaf.New(3),i==0&&(i>0||fail(1)>0),leaf.New(4);_=b", "1 2 3 -3 write -2 -1"},
		{"before first store", "i:=0;n,p=42/i,leaf.New(3)", "1 2 3 -3 write -2 -1"},
		{"new scalar", "i:=0;p,b:=leaf.New(3),42/i;_=b", "1 2 3 -1 write -2 -3"},
		{"new owner after fault", "i:=0;p,b,c:=leaf.New(3),42/i,leaf.New(4);_=b+c[0]", "1 2 3 4 -1 -4 write -2 -3"},
		{"new owner before fault", "i:=0;b,p,c:=leaf.New(3),leaf.New(4),42/i;_=b[0]+c", "1 2 3 4 -1 -3 write -2 -4"},
		{"new owner from displaced slot", "i:=0;p,b,c:=leaf.New(3),42/i,p;_=b+c[0]", "1 2 3 -1 write -2 -3"},
		{"new owner between faults", "i:=1;p,b,c,d:=leaf.New(3),42/i,p,42/(i-1);_=b+c[0]+d", "1 2 3 -1 write -2 -3"},
		{"new owner after success", "i:=1;p,b,c:=leaf.New(3),42/i,p;_=b+c[0];panic(1)", "1 2 -2 3 write -1 -3"},
		{"after first store", "i:=0;p,n=leaf.New(3),42/i", "1 2 3 -1 write -2 -3"},
		{"between stores", "i:=0;p,n,q=leaf.New(3),42/i,leaf.New(4)", "1 2 3 4 -1 -4 write -2 -3"},
		{"same destination", "i:=0;p,n,p=leaf.New(3),42/i,leaf.New(4)", "1 2 3 4 -1 -4 write -2 -3"},
		{"saved old value", "i:=0;p,n=leaf.New(3),p[0]/i", "1 2 3 -3 write -2 -1"},
		{"failed nested call", "p,n,q=leaf.New(3),fail(1)+n,leaf.New(4)", "1 2 3 -3 write -2 -1"},
		{"failed later owner", "p,n,q=leaf.New(3),n+1,factory(1)", "1 2 3 4 -4 -3 write -2 -1"},
		{"interrupted swap", "i:=0;p,n,q=q,42/i,p", "1 2 -1 write -2"},
		{"completed swap", "i:=1;p,n,q=q,5/i,p;panic(1)", "1 2 write -1 -2"},
		{"pending original", "i:=0;p,n,q=leaf.New(3),42/i,p", "1 2 3 -1 write -2 -3"},
		{"pending refill", "i:=0;p,n,q=q,42/i,leaf.New(3)", "1 2 3 -1 -3 write -2"},
		{"pending repeated write", "i:=0;p,n,p,q=q,42/i,leaf.New(3),p", "1 2 3 -1 -3 write -2"},
		{"rotation in loop", "for i:=range 2{p,n,q=q,5/(1-i),p}", "1 2 -2 write -1"},
		{"two pending originals", "r:=leaf.New(3);s:=leaf.New(4);i:=0;p,q,n,r,s=r,s,42/i,p,q;_=r[0]+s[0]", "1 2 3 4 -2 -1 write -4 -3"},
		{"second check", "r:=leaf.New(3);i,m:=1,0;p,m,q,n,r=q,1/i,r,42/(i-1),p;_=m+r[0]", "1 2 3 -1 write -3 -2"},
		{"swap before fault", "i:=0;p,q,n=q,p,42/i", "1 2 write -1 -2"},
		{"swap after fault", "i:=0;n,p,q=42/i,q,p", "1 2 write -2 -1"},
		{"factory argument", "p,q=leaf.New(3),leaf.New(fail(1))", "1 2 3 -3 write -2 -1"},
		{"factory argument before move", "p,q=q,leaf.New(fail(1))", "1 2 write -2 -1"},
		{"factory division", "i:=0;p,q=leaf.New(3),leaf.New(42/i)", "1 2 3 -3 write -2 -1"},
		{"first argument fails", "p,q=leaf.New(fail(1)),leaf.New(4)", "1 2 write -2 -1"},
		{"factory repeated slot", "p,p=leaf.New(3),leaf.New(fail(1))", "1 2 3 -3 write -2 -1"},
		{"argument after two owners", "p,q,n,p=leaf.New(3),leaf.New(4),12,leaf.New(fail(1))", "1 2 3 4 -4 -3 write -2 -1"},
		{"scalar first", "n,p=fail(1),leaf.New(3)", "1 2 write -2 -1"},
		{"scalar middle", "p,n,q=leaf.New(3),fail(1),leaf.New(4)", "1 2 3 -3 write -2 -1"},
		{"scalar last", "p,q,n=leaf.New(3),leaf.New(4),fail(1)", "1 2 3 4 -4 -3 write -2 -1"},
		{"pending move", "p,q,n=q,leaf.New(4),fail(1)", "1 2 3 -3 write -2 -1"},
		{"failed allocation", "p,n,q=leaf.New(3),fail(0),factory(1)", "1 2 3 4 -4 -3 write -2 -1"},
		{"failed division", "p,n=leaf.New(3),divide(0)", "1 2 3 -3 write -2 -1"},
		{"repeated slot", "p,n,p,n=leaf.New(3),fail(0),leaf.New(4),fail(1)", "1 2 3 4 -4 -3 write -2 -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			var helpers string
			if strings.Contains(tc.stmt, "fail(") {
				helpers += `func fail(i int)int{if i!=0{panic(2)};return 12}
`
			}
			if strings.Contains(tc.stmt, "divide(") {
				helpers += `func divide(d int)int{return 12/d}
`
			}
			if strings.Contains(tc.stmt, "factory(") {
				helpers += `func factory(i int)*leaf.Page{p:=leaf.New(4);if i!=0{panic(1)};return p}
`
			}
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+helpers+`func main(){
 p:=leaf.New(1)
 q:=leaf.New(2)
 n:=5
 defer func(){if recover()!=nil{if n==5{println("pass")}}}()
 `+tc.stmt+`
 if p[0]+q[0]+n!=0{println("bad")}
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.want)
		})
	}
}

func TestUnwindTupleCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(i int)(int,int){
 p:=leaf.New(i)
 if i==0{panic(1)}
 return p[0],i
}
func relay(i int)(int,int){
 p:=leaf.New(i)
 return read(p[0])
}
func main(){
 p:=leaf.New(4)
 x,y:=p[0],5
 defer func(){if recover()!=nil{if x==4&&y==5{println("pass")}}}()
 x,y=relay(0)
 println("unreachable")
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 3 -3 -2 write")
}

// A helper invoked during unwinding must run its own defers and free
// its page before the next helper runs. The outer borrow remains live.
func TestDeferredFailureLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n *int){*n=*n*10+p[0]}
func fail(i int,n *int){q:=leaf.New(i);defer check(q,n);panic(i)}
func main(){
	n:=0
	p:=leaf.New(1)
	defer func(){if recover()!=nil && p[0]==1 && n==23{println("pass")}}()
	defer fail(3,&n)
	defer fail(2,&n)
	panic(1)
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 2 -2 3 -3 write -1")
}

// The handler runs on both paths after the last deferred call drops
// its page, while the page captured by the handler must still be live.
func TestUnwindStatus(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"return", "return"},
		{"body panic", "panic(1)"},
		{"defer panic", "fail=true;return"},
		{"both panic", "fail=true;panic(1)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(fail *bool){
	q:=leaf.New(2)
	if *fail { panic(q[0]) }
}
func main(){
	fail:=false
	p:=leaf.New(1)
	defer func(){
		if err:=recover(); err!=nil {
			if p[0]==1 && `+strconv.FormatBool(test.name != "return")+`{println("pass")}
		}else if p[0]==1 && `+strconv.FormatBool(test.name == "return")+` {println("pass")}
	}()
	defer check(&fail)
	`+test.body+`
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 2 -2 write -1")
		})
	}
}

// A discarded result still consumes a pending panic. Later defers
// release their owners first. The outer handler must run normally.
func TestDiscardedRecoveryLifetimes(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"return", "return"},
		{"panic", "panic(1)"},
		{"defer", "fail=true;return"},
		{"both", "fail=true;panic(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(fail *bool){
    q:=leaf.New(2)
    if *fail{panic(q[0])}
}
func main(){
    fail:=false
    p:=leaf.New(1)
    defer func(){if recover()!=nil{println("wrong")}}()
    defer func(){recover();if p[0]==1{println("pass")}}()
    defer check(&fail)
    `+tc.body+`
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 2 -2 write -1")
		})
	}
}

// An active conditional handler sees the new owner after replacement.
// An inactive handler leaves the panic for the unconditional one. In
// either case the final page must remain allocated through the write.
func TestRecoveryBranchLifetimes(t *testing.T) {
	for _, flag := range []string{"true", "false"} {
		t.Run(flag, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func run(active bool){
 p:=leaf.New(1)
 defer func(){if recover()!=nil && !active && p[0]==2{println("pass")}}()
 if active{
  defer func(){if recover()!=nil && active && p[0]==2{println("pass")}}()
 }
 p=leaf.New(2)
 panic(1)
}
func main(){run(`+flag+`)}`)
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 2 -1 write -2")
		})
	}
}

func TestRecoveryBranchForwardLifetimes(t *testing.T) {
	for _, tc := range []struct{ flag, events string }{{"true", "1 2 write -2 -1"}, {"false", "1 2 -2 write -1"}} {
		t.Run(tc.flag, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inner(active bool) {
 p:=leaf.New(2)
 if active{defer func(){if recover()!=nil && p[0]==2{println("pass")}}()}
 panic(1)
}
func main(){
 p:=leaf.New(1)
 defer func(){if recover()!=nil && p[0]==1{println("pass")}}()
 inner(`+tc.flag+`)
}`)
			checkProfiles(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

// The byte ranges affect alias checking only. The backing allocation
// must be released once on both exits, including after the last read
// through a copy has switched to another element.
func TestProjectionLoanCleanup(t *testing.T) {
	for _, tc := range []struct{ name, exit string }{
		{"return", "defer func(){if recover()!=nil{println(\"bad\")}}();run(false);println(\"pass\")"},
		{"panic", "defer func(){if recover()!=nil{println(\"pass\")}}();run(true)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(fail bool){
 p:=leaf.New(1)
 q:=p
 q[1]=12
 p[1]+=8
 q[2047]=p[1]+2
 if p[1]+p[2047]!=42{println("bad")}
 if fail{panic(p[2047])}
}
func main(){`+tc.exit+`}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 -1 write")
		})
	}
}

// A copy made after a write to a disjoint element and a pair of
// mutable siblings must all leave the original allocation with run.
// Exercise both normal release and recovery in the caller.
func TestProjectionCopiesCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(fail bool)int{
 p:=leaf.New(1)
 q:=p
 p[1]=12
 a,b:=q,q
 a[2]=10
 b[2047]=20
 if fail && a[2]+b[2047]==30 {panic(p[1])}
 return p[1]+p[2]+p[2047]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(false)==42 {run(true)}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 -2 write")
}

// Once the last borrowed field has been used the whole allocation
// can change hands. Repeat the split in a worker and send it back.
func TestProjectionCopiesChannel(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan *leaf.Page){
 p:=<-c
 a,b:=p,p
 a[1]+=2
 b[2047]+=8
 c<-p
}
func main(){
 c:=make(chan *leaf.Page)
 go worker(c)
 p:=leaf.New(1)
 q:=p
 p[1]=12
 r:=q
 r[2047]=20
 c<-p
 result:=<-c
 println(result[1]+result[2047])
}`)
	checkProfiles(t, dir, "42\n")
}

// Even when a borrow may name any element of one half, there is one
// allocation and one release on either exit.
func TestArrayLoanCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int,fail bool)int{
 p:=leaf.New(1)
 x,y:=i&1023,1024+(i&1023)
 a,b:=p,p
 left,right:=&a[x],&b[y]
 *left=12
 *right=30
 if fail {panic(*left+*right)}
 return p[x]+p[y]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(0,false)==42{run(-1,true)}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 -2 write")
}

// An index saved in a local must still fault if its inferred
// interval reaches past the end. Check both the result and cleanup.
func TestArrayLoanIndexRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int)int{
 p:=leaf.New(1)
 x:=2047+(i&1)
 p[x]=42
 return p[2047]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(0)==42{run(1)}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 -1 2 -2 write")
}

func TestArrayLoanTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan *leaf.Page){
 p:=<-c
 i:=p[0]
 left,right:=&p[i&1023],&p[1024+(i&1023)]
 *left+=2
 *right+=8
 c<-p
}
func main(){
 c:=make(chan *leaf.Page)
 go worker(c)
 p:=leaf.New(1)
 i:=p[0]
 a,b:=p,p
 a[i&1023]=12
 b[1024+(i&1023)]=20
 c<-p
 result:=<-c
 println(result[1]+result[1025])
}`)
	checkProfiles(t, dir, "42\n")
}

// The proof needed for a loan is separate from the proof needed to
// omit a bounds check. Keep the fault on the second iteration, even
// when the first iteration stayed within the allocation.
func TestArrayLoanRangeRecovery(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"past end", "for i:=range 2{x:=2047+i;p[x]=42}"},
		{"negative", "for i:=range 2{p[0-i]=42}"},
		{"signed wrap", "for i:=range int8(2){x:=i+127;p[x]=42}"},
		{"changed key", "for i:=range 2{if i==1{i=2048};p[i]=42}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(fail bool)int{
 p:=leaf.New(1)
 q:=p
 for i:=range 1024{p[i]=12;q[2047-i]=30}
 if fail{`+tc.body+`}
 return p[1023]+p[1024]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(false)==42{run(true)}
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 -1 2 -2 write")
		})
	}
}

func TestArrayLoanRangeHandoff(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan *leaf.Page){
 p:=<-c
 for i:=range 1024{
  a,b:=&p[i],&p[2047-i]
  *a+=2
  *b+=8
 }
 c<-p
}
func main(){
 c:=make(chan *leaf.Page)
 go worker(c)
 p:=leaf.New(1)
 a,b:=p,p
 for i:=range 1024{a[i]=12;b[1024+i]=20}
 c<-p
 result:=<-c
 println(result[0]+result[2047],result[1023]+result[1024])
}`)
	checkProfiles(t, dir, "42 42\n")
}

// An index may be bounded even though its evaluation can fail. Preserve
// the exceptional edge before the store and release exactly one page.
func TestComposedIndexRecovery(t *testing.T) {
	for _, tc := range []struct{ name, calc string }{
		{"negative shift", "k:=7>>i; x:=4+k"},
		{"zero divisor", "k:=(i&3)%(i+1); x:=4+k"},
		{"signed left shift", "k:=int8(i)&1; x:=int(k<<7)"},
		{"signed multiplication", "k:=int8(i)&1; x:=int((k+1)*64)"},
		{"past end", "k:=1024+(i&1); x:=2*k-1"},
		{"underflow", "k:=uint16(i)&1; x:=int(0-k)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(i int)int{
 p:=leaf.New(1)
 `+tc.calc+`
 p[x]=42
 return p[x]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(0)==42{run(-1)}
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 -1 2 -2 write")
		})
	}
}

// The second index has a known parity and bound, but computing it
// can still panic. Keep the owner live until both writes finish.
func TestArrayLoanStrideRecovery(t *testing.T) {
	for _, index := range []string{"7>>i", "7/(i+1)", "lookup(i)"} {
		t.Run(index, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func lookup(i int)int{var a [2]int;return a[-2*i]}
func run(i int)int{
 p:=leaf.New(1)
 q:=p
 j:=2*(i&1023)
 p[j]=12
 k:=2*((`+index+`)&1023)+1
 q[k]=30
 return p[j]+p[k]
}
func main(){
 defer func(){if recover()!=nil{println("pass")}}()
 if run(0)==42{run(-1)}
}`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, "1 -1 2 -2 write")
		})
	}
}

func TestArrayLoanStrideHandoff(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan *leaf.Page){
 p:=<-c
 for i:=range 1024{
  a,b:=&p[2*i],&p[2047-2*i]
  *a+=2
  *b+=8
 }
 c<-p
}
func main(){
 c:=make(chan *leaf.Page)
 go worker(c)
 p:=leaf.New(1)
 a,b:=p,p
 for i:=range 1024{a[2*i]=12;b[2*i+1]=20}
 c<-p
 result:=<-c
 println(result[0]+result[2047],result[1023]+result[1024])
}`)
	checkProfiles(t, dir, "42 42\n")
}

// A copy instantiated by the exporting package propagates to its
// public caller. A second copy instantiated by main uses a local
// handler. Each releases its private page before recovery.
func TestImportedShapeCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", relayLibrary)
	write(t, dir, "bridge/b.go", `package bridge
import "example.org/check/leaf"
//go:noinline
func Read[T ~int](x T)int{
 p:=leaf.New(int(x))
 if x<0{panic(1)}
 return p[0]
}
func Call(x int)int{return Read(x)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func run(x int,direct bool)(r int){
 defer func(){if recover()!=nil{r=42}}()
 if direct{return bridge.Read(x)}
 return bridge.Call(x)
}
func main(){
 if run(40,true)==40 && run(-1,true)==42 && run(41,false)==41 && run(-1,false)==42{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	const trace = "1 -1 2 -2 3 -3 4 -4 write"
	checkUnwindTrace(t, dir, trace)
	if out, err := build(t, dir, "-ownership", "-gcflags=example.org/check/bridge=-N -l"); err != nil {
		t.Fatalf("mixed build: %v %s", err, out)
	}
	checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), trace)
	_, must := archiveCommands(t, dir)
	syms := must(testenv.GoToolPath(t), "tool", "nm", "app")
	for _, pkg := range []string{"main", "example.org/check/bridge"} {
		if !strings.Contains(syms, " T "+pkg+"..ownershipUnwind") {
			t.Errorf("missing private failure entry for %s", pkg)
		}
	}
}

// The checked call fails before producing a quotient. The caller's
// page stays live through the handler and is released once afterwards.
func TestPanicObservationLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary+"\nfunc Div(n int) int {return 5/n}\n")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
	p:=leaf.New(1)
	defer func(){
		if e,ok:=recover().(error);ok{
			if p[0]==1 && e.Error()=="runtime error: integer divide by zero"{println("pass")}
		}
	}()
	q:=leaf.Div(0)
	println(q)
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "1 write -1")
}

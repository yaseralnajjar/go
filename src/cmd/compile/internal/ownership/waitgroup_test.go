// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

const waitGroupSource = `package main
import "sync"
import "sync/atomic"
var count atomic.Int64
func add() { count.Add(42) }
func main() {
	var wg sync.WaitGroup
`

func TestWaitGroup(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"nested switch", `for i:=range 4{wg.Go(func(){switch i{case 0:wg.Go(add);case 3:return}})};wg.Wait()`},
		{"nested conditional", `wg.Go(func(){if count.Load()==0{wg.Go(add)}});wg.Wait()`},
		{"nested empty", `count.Store(42);wg.Go(func(){if count.Load()==0{wg.Go(add)}});wg.Wait()`},
		{"nested early return", `for i:=range 42{wg.Go(func(){if i!=9{return};wg.Go(add)})};wg.Wait()`},
		{"nested branches", `for i:=range 4{wg.Go(func(){
			if i==0{wg.Go(func(){count.Add(6)})}else{wg.Go(func(){count.Add(12)})}
		})};wg.Wait()`},
		{"nested runtime width", `n:=uint8(count.Load())+6;wg.Go(func(){for range n{wg.Go(func(){count.Add(7)})}});wg.Wait()`},
		{"deferred parent", `wg.Go(func(){defer add();if count.Load()==0{wg.Go(func(){count.Add(0)})}});wg.Wait()`},
		{"mixed schedules", `wg.Go(func(){if count.Load()>=0{wg.Go(func(){count.Add(14)})}});wg.Go(func(){wg.Go(func(){count.Add(28)})});wg.Wait()`},
		{"nested owner close", `c:=make(chan *int,3);for i:=range 6{wg.Go(func(){
			if i%2==0{wg.Go(func(){x:=new(int);*x=i+12;c<-x})}
		})};wg.Wait();close(c);for p:=range c{count.Add(int64(*p))}`},
		{"nested", `wg.Go(func(){wg.Go(add)});wg.Wait()`},
		{"nested deferred", `wg.Go(func(){wg.Go(func(){wg.Go(func(){defer add();return})})});wg.Wait()`},
		{"nested siblings", `wg.Go(func(){wg.Go(func(){count.Add(14)});wg.Go(func(){count.Add(28)})});wg.Wait()`},
		{"nested snapshots", `for i:=range 3{wg.Go(func(){for j:=range 4{wg.Go(func(){count.Add(int64(2*i+j))})}})};wg.Wait()`},
		{"variable roots", `n:=int(count.Load())+3;if n>7{return};for i:=range n{wg.Go(func(){for j:=range 4{wg.Go(func(){count.Add(int64(2*i+j))})}})};wg.Wait()`},
		{"variable then flat", `n:=int(count.Load())+3;if n>7{return};for range n{wg.Go(func(){wg.Go(func(){count.Add(10)})})};wg.Wait();m:=int(count.Load())-28;if m>7{return};for range m{wg.Go(func(){count.Add(6)})};wg.Wait()`},
		{"empty tree", `n:=count.Load()-(1<<63-1)-1;if n>7{return};for range n{wg.Go(func(){wg.Go(add)})};wg.Wait();add()`},
		{"nested owners", `c:=make(chan *int,7);wg.Go(func(){for i:=range 7{wg.Go(func(){p:=new(int);*p=2*i;c<-p})}});wg.Wait();close(c);for p:=range c{count.Add(int64(*p))}`},
		{"nested phases", `wg.Go(func(){wg.Go(func(){count.Add(30)})});wg.Wait();wg.Go(func(){wg.Go(func(){count.Add(12)})});wg.Wait()`},
		{"counted captures", `var a [7]int;for i:=0;i<len(a);i++{wg.Go(func(){a[i]=2*i})};wg.Wait();for i:=range a{count.Add(int64(a[i]))}`},
		{"counted explicit", `wg.Add(7);for i:=0;7>i;i=i+1{go func(x int){defer wg.Done();count.Add(2*int64(x))}(i)};wg.Wait()`},
		{"counted registrations", `for i:=0;i<7;i+=1{wg.Add(1);go func(){defer wg.Done();count.Add(2*int64(i))}()};wg.Wait()`},
		{"counted owners", `c:=make(chan *int,7);for i:=0;i<7;i++{wg.Go(func(){p:=new(int);*p=2*i;c<-p})};wg.Wait();close(c);for p:=range c{count.Add(int64(*p))}`},
		{"implicit read", `var n int;wg.Go(func(){n=n+42});wg.Wait();count.Store(int64(n))`},
		{"write in task", `x:=0;wg.Go(func(){x=42;count.Store(int64(x))});wg.Wait();if x!=42{return}`},
		{"write via range", `x:=0;wg.Go(func(){for x=range 43{count.Store(int64(x))}});wg.Wait();if x!=42{return}`},
		{"unconditional done", `wg.Add(1);go func(){add();wg.Done()}();wg.Wait()`},
		{"mutable", `n:=41;wg.Go(func(){n++});wg.Wait();count.Store(int64(n))`},
		{"record done", `type reply struct{n int};var r reply;wg.Add(1);go func(){r.n=42;wg.Done()}();wg.Wait();count.Store(int64(r.n))`},
		{"record deferred", `type reply struct{n int};var r reply;wg.Add(1);go func(){defer wg.Done();r.n=42}();wg.Wait();count.Store(int64(r.n))`},
		{"record go", `type reply struct{n int};var r reply;wg.Go(func(){r.n=42});wg.Wait();count.Store(int64(r.n))`},
		{"nested projections", `type pair struct{a,b int};r:=[2]pair{{3,4},{5,6}};wg.Go(func(){r[1].a,r[0].b=r[0].b*9,r[1].a+1});wg.Wait();if r[0].a!=3||r[1].b!=6{return};count.Store(int64(r[1].a+r[0].b))`},
		{"two stores", `x,y:=0,0;wg.Go(func(){x=39;y=3});wg.Wait();count.Store(int64(x+y))`},
		{"simultaneous", `x,y:=2,3;wg.Go(func(){x,y=y*12,x*3});wg.Wait();count.Store(int64(x+y))`},
		{"mixed captures", `type pair struct{x,y int};p:=pair{2,4};z:=8;wg.Go(func(){p.x,p.y=p.y,p.x;z+=28});wg.Wait();count.Store(int64(p.x+p.y+z))`},
		{"serial writers", `var r struct{n,m int};wg.Go(func(){r.n+=20});wg.Wait();r.n++;wg.Add(1);go func(){r.m+=r.n;wg.Done()}();wg.Wait();count.Store(int64(r.n+r.m))`},
		{"serial groups", `var other sync.WaitGroup;n:=20;wg.Go(func(){n++});wg.Wait();other.Go(func(){n*=2});other.Wait();count.Store(int64(n))`},
		{"serial cycles", `var r struct{n,m int};for range 7{wg.Go(func(){r.n+=2});wg.Wait();wg.Go(func(){r.m+=4});wg.Wait()};count.Store(int64(r.n+r.m))`},
		{"conditional", `n:=40;for range 5{wg.Go(func(){if n<42{n++}});wg.Wait()};count.Store(int64(n))`},
		{"done range", `var a [7]int;wg.Add(7);for i:=range a{go func(){a[i]=i*2;wg.Done()}()};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"scalar result", `var n int; wg.Go(func(){n=42});wg.Wait();count.Store(int64(n))`},
		{"scalar call", `n:=0;wg.Add(1);go func(){defer wg.Done();n=int(count.Load()+42)}();wg.Wait();count.Store(int64(n))`},
		{"array result", `var a [7]int;for i:=range 7{wg.Go(func(){a[i]=2*i})};wg.Wait();for i:=range 7{count.Add(int64(a[i]))}`},
		{"slice result", `a:=make([]int64,7);wg.Add(7);for i:=range 7{go func(){defer wg.Done();a[i]=2*int64(i)}()};wg.Wait();for i:=range 7{count.Add(a[i])}`},
		{"named mixed", `wg.Go(add);wg.Go(func(){count.Add(0)});wg.Wait()`},
		{"boolean result", `a:=make([]bool,64);for i:=range 64{wg.Go(func(){a[i]=i<42})};wg.Wait();for i:=range 64{if a[i]{count.Add(1)}}`},
		{"floating point", `var a [3]float64;for i:=range 3{wg.Go(func(){a[i]=float64(14*i)})};wg.Wait();for i:=range 3{count.Add(int64(a[i]))}`},
		{"empty", `wg.Wait();add()`},
		{"literal", `wg.Wait();other:=sync.WaitGroup{};other.Go(add);other.Wait()`},
		{"reused", `wg.Go(func(){count.Add(40)});wg.Wait();wg.Add(1);go func(){defer wg.Done();count.Add(2)}();wg.Wait()`},
		{"result phases", `var x int;wg.Go(func(){x=20});wg.Wait();var a [2]int;for i:=range 2{wg.Go(func(){a[i]=x/2+i*2})};wg.Wait();count.Store(int64(x+a[0]+a[1]))`},
		{"deferred call", `wg.Go(func(){defer add()});wg.Wait()`},
		{"empty body", `wg.Go(func(){});wg.Wait();add()`},
		{"explicit done", `wg.Add(1);go func(){defer wg.Done()}();wg.Wait();add()`},
		{"deferred on return", `wg.Add(1);go func(){defer wg.Done();defer add();return}();wg.Wait()`},
		{"conditional defer", `for i:=range 8{wg.Go(func(){if i==3{defer add();return}})};wg.Wait()`},
		{"immutable during task", `x:=1;x=41;wg.Go(func(){count.Store(int64(x))});wg.Wait();x=1;count.Add(int64(x))`},
		{"read after wait", `var x int;wg.Go(func(){x=42});wg.Wait();f:=func()int{return x};count.Store(int64(f()))`},
		{"single", `wg.Go(func(){add()});wg.Wait()`},
		{"named", `wg.Go(add);wg.Wait()`},
		{"mixed", `for i:=range 4{wg.Go(func(){count.Add(int64(i+1))})};wg.Add(1);go func(){defer wg.Done();count.Add(32)}();wg.Wait()`},
		{"capture", `for i:=range 7{wg.Go(func(){count.Add(2*int64(i))})};wg.Wait()`},
		{"group", `wg.Add(7);for i:=range 7{go func(){defer wg.Done();count.Add(2*int64(i))}()};wg.Wait()`},
		{"explicit", `wg.Add(7);for i:=range 7{go func(x int){defer wg.Done();count.Add(2*int64(x))}(i)};wg.Wait()`},
		{"per launch", `for i:=range 7{wg.Add(1);go func(){defer wg.Done();count.Add(2*int64(i))}()};wg.Wait()`},
		{"early exit", `for i:=range 64{wg.Go(func(){if i>=42{return};count.Add(1)})};wg.Wait()`},
		{"explicit return", `wg.Add(1);go func(){defer wg.Done();add();return}();wg.Wait()`},
		{"two groups", `var other sync.WaitGroup;wg.Go(func(){count.Add(2)});other.Go(func(){count.Add(40)});other.Wait();wg.Wait()`},
		{"already done", `wg.Go(add);wg.Wait();wg.Wait()`},
		{"owner", `c:=make(chan *int,1);wg.Go(func(){x:=new(int);*x=42;c<-x});wg.Wait();p:=<-c;count.Store(int64(*p))`},
		{"before wait", `c:=make(chan int);wg.Go(func(){x:=<-c;count.Store(int64(x))});c<-42;wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+`;if count.Load()==42{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWaitGroupReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shared result", `var x int;for i:=range 2{wg.Go(func(){x=i})};wg.Wait();count.Store(int64(x))`},
		{"multiple writers", `var x int;wg.Go(func(){x=42});wg.Go(func(){x=41});wg.Wait();count.Store(int64(x))`},
		{"too short", `var a [2]int;for i:=range 3{wg.Go(func(){a[i]=i})};wg.Wait();count.Store(int64(a[0]))`},
		{"wrong index", `var a [3]int;for i:=range 3{wg.Go(func(){a[0]=i})};wg.Wait();count.Store(int64(a[0]))`},
		{"slice alias", `a:=make([]int,3);b:=a;for i:=range 3{wg.Go(func(){a[i]=i})};wg.Wait();count.Store(int64(b[0]))`},
		{"another capture", `a:=make([]int,3);f:=func()int{return a[0]};for i:=range 3{wg.Go(func(){a[i]=i})};wg.Wait();count.Store(int64(f()))`},
		{"modified index", `var a [3]int;for i:=range 3{wg.Go(func(){i=0;a[i]=1})};wg.Wait();count.Store(int64(a[0]))`},
		{"read before wait", `var n int;wg.Go(func(){n=42});count.Store(int64(n));wg.Wait()`},
		{"early return", `var n int;wg.Go(func(){if count.Load()==0{return};n=42});wg.Wait();count.Store(int64(n))`},
		{"incomplete reuse", `wg.Go(add);wg.Wait();wg.Add(1);wg.Wait()`},
		{"unbalanced reuse", `wg.Go(add);wg.Wait();go func(){defer wg.Done();add()}();wg.Wait()`},
		{"unjoined write", `x:=0;wg.Go(func(){count.Store(int64(x))});x=1;wg.Wait()`},
		{"captured borrow", `x:=0;wg.Go(func(){p:=&x;*p=1});wg.Wait();count.Store(int64(x))`},
		{"destination argument", `a:=make([]int,4);wg.Add(4);for i:=range 4{go func(v int){defer wg.Done();a[i]=v}(a[0])};wg.Wait()`},
		{"destination closure", `a:=make([]int,4);wg.Add(4);for i:=range 4{go func(v int){defer wg.Done();a[i]=v}(func()int{return a[0]}())};wg.Wait()`},
		{"negative", `wg.Add(-1);wg.Wait()`},
		{"too many", `wg.Add(65);wg.Wait()`},
		{"unmatched", `wg.Add(2);go func(){defer wg.Done();add()}();wg.Wait()`},
		{"overcommit", `wg.Add(1);for range 2{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"late add", `go func(){defer wg.Done();add()}();wg.Add(1);wg.Wait()`},
		{"skipped done", `wg.Add(1);go func(){if count.Load()==0{return};wg.Done()}();wg.Wait()`},
		{"early done", `x:=0;wg.Add(1);go func(){wg.Done();x++}();wg.Wait();println(x)`},
		{"deferred after done", `x:=0;wg.Add(1);go func(){defer func(){x++}();wg.Done()}();wg.Wait();println(x)`},
		{"two direct completions", `wg.Add(1);go func(){wg.Done();wg.Done()}();wg.Wait()`},
		{"aliased element", `var a [3]int;v:=a[:];wg.Go(func(){a[0]++});wg.Wait();println(v[0])`},
		{"aliased field", `var r struct{n int};p:=&r.n;wg.Go(func(){r.n++});wg.Wait();println(*p)`},
		{"later reader", `var r struct{n int};wg.Go(func(){r.n++});go func(){println(r.n)}();wg.Wait()`},
		{"cross group", `var other sync.WaitGroup;n:=1;wg.Go(func(){n++});other.Go(func(){n+=2});other.Wait();wg.Wait();println(n)`},
		{"other reader", `var r struct{n int};go func(){println(r.n)}();wg.Go(func(){r.n++});wg.Wait()`},
		{"two writers", `var r struct{n int};wg.Go(func(){r.n++});wg.Go(func(){r.n++});wg.Wait()`},
		{"premature observation", `var r struct{n int};wg.Go(func(){r.n++});println(r.n);wg.Wait()`},
		{"partially written", `x,y:=0,0;wg.Go(func(){x++;if count.Load()==0{return};y++});wg.Wait();println(x,y)`},
		{"double done", `wg.Add(1);go func(){defer wg.Done();wg.Done()}();wg.Wait()`},
		{"done in Go", `wg.Go(func(){defer wg.Done();add()});wg.Wait()`},
		{"missing wait", `wg.Go(add)`},
		{"conditional", `if count.Load()==0{wg.Go(add)};wg.Wait()`},
		{"changed count", `n:=4;wg.Add(n);n--;for range n{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"other group", `var other sync.WaitGroup;wg.Add(1);go func(){defer other.Done();add()}();wg.Wait()`},
		{"conditional early close", `c:=make(chan int,1);wg.Go(func(){if count.Load()==0{wg.Go(func(){c<-1})}});close(c);wg.Wait()`},
		{"conditional unguarded", `v:=0;for i:=range 4{wg.Go(func(){if i<3{wg.Go(func(){v++})}})};wg.Wait();println(v)`},
		{"conditional mixed group", `var other sync.WaitGroup;wg.Go(func(){if count.Load()==0{other.Go(add)};wg.Go(add)});wg.Wait();other.Wait()`},
		{"conditional self wait", `wg.Go(func(){if count.Load()==0{wg.Go(add)};wg.Wait()});wg.Wait()`},
		{"conditional overflow", `for range 65536{wg.Go(func(){if count.Load()>0{for range 65536{wg.Go(add)}}})};wg.Wait()`},
		{"nested cross group", `var other sync.WaitGroup;wg.Go(func(){other.Go(add)});wg.Wait();other.Wait()`},
		{"nested dynamic", `n:=count.Load();wg.Go(func(){for range n{wg.Go(add)}});wg.Wait()`},
		{"nested write", `for i:=range 4{wg.Go(func(){wg.Go(func(){i++})})};wg.Wait()`},
		{"variable root overflow", `n:=count.Load();if n>65536{return};for range n{wg.Go(func(){for range 65536{wg.Go(add)}})};wg.Wait()`},
		{"mutated root count", `n:=count.Load();if n>7{return};for range n{wg.Go(func(){wg.Go(add)})};n--;wg.Wait()`},
		{"nested overflow", `for range 65536{wg.Go(func(){for range 65536{wg.Go(add)}})};wg.Wait()`},
		{"nested early close", `c:=make(chan int,1);wg.Go(func(){wg.Go(func(){c<-1})});close(c);wg.Wait()`},
		{"copied", `wg.Go(add);x:=wg;x.Wait();wg.Wait()`},
		{"address", `wg.Go(add);p:=&wg;p.Wait();wg.Wait()`},
		{"method value", `f:=wg.Wait;wg.Go(add);f();wg.Wait()`},
		{"mutated counter", `for i:=0;i<4;i++{wg.Go(func(){i++})};wg.Wait()`},
		{"nested counter write", `for i:=0;i<4;i++{wg.Go(func(){func(){i++}()})};wg.Wait()`},
		{"counter address", `for i:=0;i<4;i++{wg.Go(func(){p:=&i;*p++})};wg.Wait()`},
		{"changing limit", `n:=4;for i:=0;i<n;i++{wg.Go(func(){n--})};wg.Wait()`},
		{"call limit", `for i:=0;i<int(count.Load());i++{wg.Go(add)};wg.Wait()`},
		{"inclusive counter", `for i:=uint8(0);i<=255;i++{wg.Go(add)};wg.Wait()`},
		{"reused counter", `i:=0;for i=0;i<7;i++{wg.Go(func(){count.Add(int64(i))})};wg.Wait()`},
		{"owner alias", `p:=new(int);wg.Go(func(){*p=42});wg.Wait();count.Store(int64(*p))`},
		{"nil task", `var f func();wg.Go(f);wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection: %v %s", err, out)
			}
		})
	}
}

func TestWaitGroupDeclaration(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	for _, tc := range []struct{ fields, method string }{
		{"state uint64; sema uint32", "Add(delta int32)"},
		{"state uint64; sema uint32", "Add(delta ...int)"},
		{"state uint64; sema uint32", "Go(f func(int))"},
		{"state uint64; sema uint32", "Go(f func() int)"},
		{"state uint64; sema uint32", "Wait() bool"},
		{"state uint64; sema uint32", "Done(delta int)"},
		{"state uint64; sema uint32", "Wait() {println(1)}"},
		{"state uint64; sema uint32", "Wait() {}"},
		{"state uint32; sema uint64", "Wait()"},
		{"state uint64", "Done()"},
		{"state *int; sema uint32", "Go(f func())"},
	} {
		write(t, dir, "invalid.go", "package sync\ntype WaitGroup struct{"+tc.fields+"}\nfunc(w *WaitGroup) "+tc.method+"\n")
		out, err := run(testenv.GoToolPath(t), "tool", "compile", "-ownership", "-std", "-complete", "-p", "sync", "-o", "invalid.a", "invalid.go")
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s, %s: %v %s", tc.fields, tc.method, err, out)
		}
	}
}

func TestWaitGroupDiagnostics(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"reused count", `n:=2;for range n{wg.Go(add)};go func(){wg.Wait()}();n=0`, "immutable integer count"},
		{"unbounded", `n:=int(count.Load());for range n{wg.Go(add)};wg.Wait()`, "proven upper bound"},
		{"done", `n:=int(count.Load());for range n{wg.Add(1);go func(){defer wg.Done();add()}()};wg.Wait()`, "proven upper bound"},
		{"registration", `wg.Add(-1);wg.Wait()`, "positive bounded task count"},
		{"alias", `w:=&wg;w.Wait()`, "local group"},
		{"missing wait", `wg.Go(add)`, "matching Wait"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, tc.want) || !strings.Contains(out, "ownership:") || strings.Contains(out, "mutex operation") || strings.Contains(out, "panic:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("%v: expected WaitGroup diagnostic containing %q, got %v %s", flags, tc.want, err, out)
				}
			}
		})
	}
}

func TestWaitGroupInterleaved(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"variable", `n:=uint8(count.Load())+7
 for i:=range n {
  wg.Go(func(){count.Add(int64(i))})
  wg.Go(func(){wg.Go(add)})
  wg.Go(func(){count.Add(int64(i)*2)})
 }
 wg.Wait()
 println(count.Load())`, "357\n"},
		{"empty", `n:=int8(count.Load())-1
 for range n { wg.Go(add);wg.Go(add) }
 wg.Wait()
 wg.Go(add)
 wg.Wait()
 println(count.Load())`, "42\n"},
		{"variable close", `ch:=make(chan int,30);n:=uint8(count.Load())%10+1
 for i:=range n {wg.Go(func(){ch<-int(i)+4});wg.Go(func(){ch<-2*int(i)+5})}
 wg.Wait()
 close(ch)
 sum:=0
 for n:=range ch {sum+=n}
 println(sum)`, "9\n"},
		{"three sites", `var mu sync.Mutex
 var a,b,c int
 for i:=range 37{
 wg.Go(func(){mu.Lock();a+=i;mu.Unlock()})
 wg.Go(func(){mu.Lock();b+=i*2;mu.Unlock()})
 wg.Go(func(){mu.Lock();c+=i*3;mu.Unlock()})
 }
 wg.Wait()
 println(a,b,c)`, "666 1332 1998\n"},
		{"two groups", `var other sync.WaitGroup
 var mu sync.Mutex
 var n int
 for i:=range 10{
 wg.Go(func(){mu.Lock();n+=i;mu.Unlock()})
 other.Go(func(){mu.Lock();n+=2*i;mu.Unlock()})
 }
 wg.Wait();other.Wait()
 println(n)`, "135\n"},
		{"join before close", `ch:=make(chan int,20)
 for i:=range uint8(10){wg.Go(func(){ch<-int(i)});wg.Go(func(){ch<-2*int(i)})}
 wg.Wait()
 close(ch)
 sum:=0
 for n:=range ch {sum+=n}
 println(sum)`, "135\n"},
		{"descendants", `for range 7{
 wg.Go(func(){wg.Go(add)})
 wg.Go(add)
 }
 wg.Wait()
 println(count.Load())`, "588\n"},
		{"slice elements", `s:=[]int{3,4,8,12}
 for i,v:=range s{
 wg.Go(func(){count.Add(int64(i))})
 wg.Go(func(){count.Add(int64(v))})
 }
 wg.Wait()
 println(count.Load())`, "33\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestWaitGroupInterleavedReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"missing join", `var g sync.WaitGroup; for range 4 {wg.Go(add);g.Go(add)};wg.Wait()`},
		{"unmatched reservation", `wg.Add(1);for range 4 {wg.Go(add);wg.Go(add)};wg.Wait()`},
		{"changed index", `for i:=range 4 {wg.Go(add);i=7;wg.Go(func(){count.Add(int64(i))})};wg.Wait()`},
		{"partial launch", `for i:=range 4 {wg.Go(add);if i==2{continue};wg.Go(add)};wg.Wait()`},
		{"premature close", `ch:=make(chan int,8);for range 4 {wg.Go(func(){ch<-1});wg.Go(func(){ch<-2})};close(ch);wg.Wait()`},
		{"incomplete join", `var g sync.WaitGroup;var mu sync.Mutex;var n int;for range 4{wg.Go(func(){mu.Lock();n++;mu.Unlock()});g.Go(func(){mu.Lock();n++;mu.Unlock()})};wg.Wait();println(n);g.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"strings"
	"testing"
)

// The second and third launch sites must select their own adapter arms
// even when the first site uses only part of its capture array.
func TestWorkerLimit(t *testing.T) {
	for _, n := range []int{-1, 0, 1, 31, 32} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func Send(c chan<- int, base,i int) { c<-base+i }
`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
//go:noinline
func size()int{return %d}
func other(c chan int, i int){c<-100+i}
func last(c chan int){c<-10000}
func main(){
 a:=make(chan int,3)
 b:=make(chan int)
 c:=make(chan int)
 n:=size()
 if n>32{return}
 for i:=range n{go leaf.Send(a,20,i)}
 m:=min(size(),31)
 for i:=range m{go other(b,i)}
 go last(c)
 if <-c!=10000{return}
 sum:=0
 for range n{sum+=<-a}
 for range m{sum+=<-b}
 if sum==%d{println("ok")}
}`, n, workerSum(20, n)+workerSum(100, min(n, 31))))
			checkProfiles(t, dir, "ok\n")
		})
	}
}
func workerSum(base, n int) int {
	sum := 0
	for i := range n {
		sum += base + i
	}
	return sum
}

func TestWorkerBoundProof(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		pass       bool
	}{
		{"immutable local", "n:=2;for i:=range n{go send(c,i)};if <-c + <-c != 1{return}", true},
		{"masked", "n:=size()&31;for i:=range n{go send(c,i)}", true},
		{"direct min", "for range min(size(),32){go signal(c)}", true},
		{"last slot", "if size()<0{return};n:=size();if n>=65{return};for i:=range n{go send(c,i)}", true},
		{"scope", "n:=size();if n<0{if n>64{return}};for i:=range n{go send(c,i)}", false},
		{"changed", "n:=size();if n>64{return};n=65;for i:=range n{go send(c,i)}", false},
		{"borrowed", "n:=size();if n>64{return};change(&n);for i:=range n{go send(c,i)}", false},
		{"total", "n:=size();if n>64{return};for i:=range n{go send(c,i)};go signal(c)", true},
		{"narrow", "n:=size();if uint8(n)>32{return};for i:=range n{go send(c,i)}", false},
		{"disjunction", "n:=size();if n>64&&n<80{return};for i:=range n{go send(c,i)}", false},
		{"negative mask", "n:=size() & -2;for i:=range n{go send(c,i)}", false},
		{"wide", "n:=uint64(size());if int64(n)>63{return};for range n{go signal(c)}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan int,i int){c<-i}
func signal(c chan int){c<-1}
func change(p *int){*p=100}
//go:noinline
func size() int{return 3}
func main(){c:=make(chan int,4);`+tc.code+`;println("ok")}`)
			if tc.pass {
				checkProfiles(t, dir, "ok\n")
				return
			}
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected bound rejection: %v %s", err, out)
			}
		})
	}
}

func TestVariableGroup(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"counted group", `for i:=0;i<n;i++{wg.Go(func(){count.Add(int64(i+1))})};wg.Wait()`},
		{"new group task", `for i:=range n{wg.Go(func(){count.Add(int64(i+1))})};wg.Wait()`},
		{"per iteration", `for i:=range n{wg.Add(1);go func(){defer wg.Done();count.Add(int64(i+1))}()};wg.Wait()`},
		{"preceding add", `wg.Add(n);for i:=range n{go func(){defer wg.Done();count.Add(int64(i+1))}()};wg.Wait()`},
		{"overlapping groups", `var b sync.WaitGroup;for i:=range n{wg.Go(func(){count.Add(int64(i+1))})};for range n{b.Go(func(){count.Add(1)})};b.Wait();wg.Wait();count.Add(-int64(n))`},
		{"bounded result", `var a [8]int;for i:=range n{wg.Go(func(){a[i]=i+1})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
	} {
		for _, size := range []int{0, 3, 8} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, size), func(t *testing.T) {
				dir := setup(t)
				write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
 n:=size()
 if n<0 || n>8{return}
 %s
 wg.Go(add)
 wg.Wait()
 if count.Load()==%d{println("ok")}
}
//go:noinline
func size() int{return %d}
`, tc.code, 42+workerSum(1, size), size))
				checkProfiles(t, dir, "ok\n")
			})
		}
	}
}

func TestVariableGroupSum(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		want       int
	}{
		{"later fixed", `if n>8{return};for range n{wg.Go(add)};wg.Go(add);wg.Wait()`, 4},
		{"later variable", `if n>8{return};for range n{wg.Go(add)};for range n{wg.Go(add)};wg.Wait()`, 6},
		{"mixed phase", `if n>8{return};wg.Go(add);for range n{wg.Go(add)};wg.Wait()`, 4},
		{"independent bounds", `m:=size()+1;if n>8||m>8{return};for range n{wg.Go(add)};for range m{wg.Go(add)};wg.Wait()`, 7},
		{"separate reservations", `m:=size()+1;if n<0||n>8||m<0||m>8{return};wg.Add(n);for range n{go func(){defer wg.Done();add()}()};wg.Add(m);for range m{go func(){defer wg.Done();add()}()};wg.Wait()`, 7},
		{"narrow and negative", `k:=int8(n); m:=int64(n-3)+(-1<<63); if m>8{return}; for range k{wg.Go(add);wg.Go(add)};for range m{wg.Go(add)};wg.Go(add);wg.Wait()`, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
 n:=size()
 %s
 if count.Load()==%d{println("ok")}
}
//go:noinline
func size()int{return 3}
`, tc.code, 42*tc.want))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestVariableGroupReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"negative add", `if n>8{return};wg.Add(n);for range n{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"different count", `if n<0||n>8{return};m:=size();if m<0||m>8{return};wg.Add(n);for range m{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"constant tickets", `if n>8{return};wg.Add(2);for range n{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"combined overflow", `if n>1<<30{return};for range n{wg.Go(add)};for range n{wg.Go(add)};wg.Wait()`},
		{"second bound changed", `m:=size();if n>8||m>8{return};for range n{wg.Go(add)};for range m{wg.Go(add)};m++;wg.Wait()`},
		{"second reservation mismatch", `m:=size();if n<0||n>8||m<0||m>8{return};for range n{wg.Go(add)};wg.Add(n);for range m{go func(){defer wg.Done();add()}()};wg.Wait()`},
		{"changed after launch", `if n>8{return};for range n{wg.Go(add)};n++;wg.Wait()`},
		{"mutated during launch", `if n>8{return};for range n{wg.Go(func(){n--})};wg.Wait()`},
		{"result too short", `if n>8{return};var a [7]int;for i:=range n{wg.Go(func(){a[i]=1})};wg.Wait();_=a[0]`},
		{"delayed write", `if n>8{return};x:=0;for range n{wg.Go(func(){x=1})};println(x);wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+"n:=size();"+tc.code+"}\n//go:noinline\nfunc size()int{return 2}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestOrderedReceiveCondition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(a,b chan int) {
 a<-11
 b<-3
 a<-9
}
func main(){
 a:=make(chan int)
 b:=make(chan int)
 go send(a,b)
 if (<-a - <-b) * <-a == 72 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestConditionalReceive(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"worker", `func w(c chan int,yes bool){if yes && <-c==1{c<-1}}
func main(){c:=make(chan int);go w(c,true);c<-1;if <-c==1{println("ok")}}`},
		{"skip worker", `func w(c chan int,yes bool){if yes&&<-c==1{return};c<-4}
func main(){c:=make(chan int);go w(c,false);if <-c==4{println("ok")}}`},
		{"nested", `func w(c chan int){c<-1;c<-2;c<-3;c<-4}
func main(){
	c:=make(chan int)
	go w(c)
	if <-c==1 && (<-c==2 || <-c==0) && <-c==3 {if <-c==4{println("ok")}}
}`},
		{"alternatives", `func w(c chan bool){c<-false;c<-true;c<-false}
func main(){
	c:=make(chan bool)
	go w(c)
	if <-c && <-c || <-c && !<-c {println("ok")}
}`},
		{"order", `func w(c chan int){c<-1;c<-5;c<-3}
func main(){c:=make(chan int);go w(c);if <-c!=0 && <-c - <-c==2{println("ok")}}`},
		{"effect", `func take(n *int)bool{*n++;return *n==1}
func w(c chan int){c<-7}
func main(){c:=make(chan int);go w(c);n:=0;if take(&n)&&<-c==7&&n==1{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// The exchange may not move ahead of an effect in the same operand.
// A conditional pointer receive still needs a named owner.
func TestRejectEffectfulReceive(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"call", `func f()int{println("first");return 1}
func w(c chan int,b bool){if b&&f()+<-c==1{println("ok")}}
func main(){c:=make(chan int);go w(c,true);c<-0}`},
		{"pointer", `func w(c chan *int,b bool){if b&&*<-c==1{println("ok")}}
func main(){c:=make(chan *int);go w(c,true);p:=new(int);c<-p}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.body)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected rejection: %v %s", err, out)
				}
			}
		})
	}
}

func TestWorkerPrefix(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"direct", `for _,v:=range a[:n]{go send(out,v)};for range n{total+=<-out}`},
		{"joined", `var wg sync.WaitGroup;for _,v:=range a[:n]{wg.Go(func(){out<-v})};wg.Wait();close(out);for v:=range out{total+=v}`},
		{"saved", `var wg sync.WaitGroup;part:=a[:n];wg.Add(n);for _,v:=range part{go func(){defer wg.Done();out<-v}()};go func(){wg.Wait();close(out)}();for v:=range out{total+=v}`},
		{"shared count", `var x,y sync.WaitGroup;for _,v:=range a[:n]{x.Go(func(){out<-v})};for i:=range a[0:n]{y.Go(func(){out<-i+1})};go func(){y.Wait();x.Wait();close(out)}();for v:=range out{total+=v};total-=n*(n+1)/2`},
	} {
		for _, n := range []int{0, 5, 65} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, n), func(t *testing.T) {
				dir := setup(t)
				imports := ""
				if tc.name != "direct" {
					imports = `import "sync"`
				}
				write(t, dir, "main.go", fmt.Sprintf(`package main
%s
//go:noinline
func size()int{return %d}
func send(out chan int,v int){out<-v}
func main(){
 n:=size()
 if n<0||n>65{return}
 var a [65]int
 for i:=range a{a[i]=i+1}
 out:=make(chan int,65)
 total:=0
 %s
 if total==n*(n+1)/2{println("ok")}
}`, imports, n, tc.body))
				checkProfiles(t, dir, "ok\n")
			})
		}
	}
}

func TestWorkerPrefixRounds(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 129} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+fmt.Sprintf(`
 n:=size()
 if n<0||n>129{return}
 a:=make([]int,129)
 for i:=range a{a[i]=i+1}
 part:=a[:n]
 for range 3{
  for _,v:=range part{wg.Go(func(){count.Add(int64(v))})}
  wg.Wait()
 }
 if count.Load()==int64(3*n*(n+1)/2){println("ok")}
}
//go:noinline
func size()int{return %d}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestWorkerPrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"offset", `for _,v:=range a[1:n]{wg.Go(func(){out<-v})}`},
		{"change count", `p:=a[:n];n--;for _,v:=range p{wg.Go(func(){out<-v})}`},
		{"change header", `p:=a[:n];p=p[:1];for _,v:=range p{wg.Go(func(){out<-v})}`},
		{"change through address", `p:=a[:n];q:=&n;*q=1;for _,v:=range p{wg.Go(func(){out<-v})}`},
		{"extra registration", `wg.Add(n+1);for _,v:=range a[:n]{go func(){defer wg.Done();out<-v}()}`},
		{"different registration", `m:=size();if m<0||m>8{return};wg.Add(m);for _,v:=range a[:n]{go func(){defer wg.Done();out<-v}()}`},
		{"reused value", `var v int;for _,v=range a[:n]{wg.Go(func(){out<-v})}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
//go:noinline
func size()int{return 5}
func main(){
 n:=size()
 if n<1||n>8{return}
 var a [8]int
 out:=make(chan int,8)
 var wg sync.WaitGroup
 `+tc.body+`
 wg.Wait()
 close(out)
}`)
			rejectProfiles(t, dir)
		})
	}
}

// A launch count must be the same on every execution. In particular,
// the old language semantics share the index between the post statement
// and a closure. Rewriting that loop would silently remove a race.
func TestCountedLaunchBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, version, loop string }{
		{"shared index", "1.21", "for i:=0;i<4;i++{go func(){c<-i}()}"},
		{"erased", "1.27", "for i:=0;false;i++{go send(c,i)}"},
		{"stride", "1.27", "for i:=0;i<4;i+=2{go send(c,i)}"},
		{"descending", "1.27", "for i:=0;i<4;i--{go send(c,i)}"},
		{"nonzero", "1.27", "for i:=1;i<4;i++{go send(c,i)}"},
		{"counter write", "1.27", "for i:=0;i<4;i++{go send(c,i);i++}"},
		{"changed limit", "1.27", "n:=4;for i:=0;i<n;i++{go send(c,i);n--}"},
		{"post call", "1.27", "for i:=0;i<4;i=step(i){go send(c,i)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "go.mod", "module example.org/check\ngo "+tc.version+"\n")
			write(t, dir, "main.go", `package main
func send(c chan int,i int){c<-i}
func step(i int)int{return i+1}
func main(){c:=make(chan int,4);`+tc.loop+`;println(<-c)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected launch rejection: %v %s", err, out)
			}
		})
	}
}

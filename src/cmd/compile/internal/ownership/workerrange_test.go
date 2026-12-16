// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestWorkerInput(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"slice", `a:=[]int{2,8,32};for _,v:=range a{wg.Go(func(){count.Add(int64(v))})};wg.Wait()`},
		{"array", `a:=[3]int{2,8,32};for _,v:=range a{wg.Go(func(){count.Add(int64(v))})};wg.Wait()`},
		{"array result", `a:=[3]int{1,6,32};var b [3]int;for i,v:=range a{wg.Go(func(){b[i]=v+i})};wg.Wait();for _,v:=range b{count.Add(int64(v))}`},
		{"slice result", `a:=[]int{1,6,32};b:=make([]int,3);for i,v:=range a{wg.Go(func(){b[i]=v+i})};wg.Wait();for _,v:=range b{count.Add(int64(v))}`},
		{"array in place", `a:=[3]int{1,6,32};for i,v:=range a{wg.Go(func(){a[i]=v+i})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"slice in place", `a:=[]int{1,6,32};for i,v:=range a{wg.Go(func(){a[i]=v+i})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"filled slice", `a:=make([]int,7);for i:=range a{a[i]=i};for i,v:=range a{wg.Go(func(){a[i]=v*2})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"filled array", `var a [7]int;for i:=range a{a[i]=i};for i,v:=range a{wg.Go(func(){a[i]=v*2})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"phases", `a:=[]int{1,2,4};for i,v:=range a{wg.Go(func(){a[i]=v*2})};wg.Wait();for i,v:=range a{wg.Go(func(){a[i]=v*3})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"initialize", `a:=make([]int,7,32);for i:=range a{wg.Go(func(){a[i]=2*i})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"no index", `var a [2]uint;for range a{wg.Go(func(){count.Add(21)})};wg.Wait()`},
		{"indexed output", `var a [7]int;for i:=range a{wg.Go(func(){a[i]=i*2})};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"registered", `a:=[]int{1,6,32};wg.Add(3);for i,v:=range a{go func(){defer wg.Done();a[i]=v+i}()};wg.Wait();for _,v:=range a{count.Add(int64(v))}`},
		{"each", `a:=[]int{2,8,32};for _,v:=range a{wg.Add(1);go func(){defer wg.Done();count.Add(int64(v))}()};wg.Wait()`},
		{"snapshot", `a:=[]int{2,8,32};for _,v:=range a{wg.Go(func(){count.Add(int64(v))})};clear(a);wg.Wait()`},
		{"single", `a:=[]float64{21};for i,v:=range a{wg.Go(func(){a[i]=2*v})};wg.Wait();count.Store(int64(a[0]))`},
		{"literal", `var a [2]int32;for i:=range a{wg.Go(func(){a[i]=-1})};wg.Wait();if a[0]==-1&&a[1]==-1{count.Store(42)}`},
		{"byte", `var a [3]byte;for i:=range a{wg.Go(func(){a[i]=255})};wg.Wait();if a[0]==255&&a[1]==255&&a[2]==255{count.Store(42)}`},
		{"signed", `a:=[]int32{-1,-2,-3};for i,v:=range a{wg.Go(func(){a[i]=v+int32(i)})};wg.Wait();if a[0]==-1&&a[1]==-1&&a[2]==-1{count.Store(42)}`},
		{"high bit", `var a [8]uint32;for i:=range a{wg.Go(func(){a[i]=^uint32(i)})};wg.Wait();for i,v:=range a{if v!=^uint32(i){return}};count.Store(42)`},
		{"bool", `type Flag bool;var a [64]Flag;for i:=range a{wg.Go(func(){a[i]=i>=22})};wg.Wait();for _,v:=range a{if v{count.Add(1)}}`},
		{"named", `type Number int16;a:=[]Number{2,8,32};for _,v:=range a{wg.Go(func(){count.Add(int64(v))})};wg.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", waitGroupSource+tc.body+`;if count.Load()==42{println("pass")}}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerInputDirect(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"argument", `for _,v:=range a{go send(c,v)}`},
		{"capture", `for _,v:=range a{go func(){c<-v}()}`},
		{"index", `for i:=range a{go send(c,a[i])}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan int,v int){c<-v}
func main(){
	c:=make(chan int,3)
	a:=[]int{2,8,32}
	`+tc.body+`
	clear(a)
	n:=0
	for range 3{n+= <-c}
	if n==42{println("pass")}
}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestWorkerInputReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"dynamic", `n:=2;a:=make([]int,n);for i:=range a{wg.Go(func(){a[i]=42})};wg.Wait()`},
		{"shortened", `a:=make([]int,4);a=a[:2];for i:=range a{wg.Go(func(){a[i]=42})};wg.Wait()`},
		{"append", `a:=make([]int,4);a=append(a,1);for i:=range a{wg.Go(func(){a[i]=42})};wg.Wait()`},
		{"alias", `a:=[]int{2,8,32};b:=a;for i,v:=range a{wg.Go(func(){a[i]=v+1})};wg.Wait();count.Add(int64(b[0]))`},
		{"element alias", `a:=[]int{2,8,32};p:=&a[0];for i,v:=range a{wg.Go(func(){a[i]=v})};wg.Wait();count.Add(int64(*p))`},
		{"view", `a:=[]int{2,8,32};b:=a[:2];for i,v:=range a{wg.Go(func(){a[i]=v})};wg.Wait();count.Add(int64(b[0]))`},
		{"retained closure", `a:=[]int{2,8,32};f:=func()int{return a[0]};for i,v:=range a{wg.Go(func(){a[i]=v})};wg.Wait();count.Add(int64(f()))`},
		{"overlapping argument", `a:=[]int{1,2,3};wg.Add(3);for i,v:=range a{go func(x int){defer wg.Done();a[i]=x+v}(a[0])};wg.Wait()`},
		{"cross element", `a:=[]int{2,8,32};for i,v:=range a{wg.Go(func(){a[i]=v+a[0]})};wg.Wait()`},
		{"wrong destination", `a:=[]int{2,8,32};for _,v:=range a{wg.Go(func(){a[0]=v})};wg.Wait()`},
		{"read before wait", `a:=[]int{2,8,32};for i,v:=range a{wg.Go(func(){a[i]=v})};count.Store(int64(a[0]));wg.Wait()`},
		{"assigned", `a:=[]int{1,2};var v int;for _,v=range a{wg.Go(func(){count.Add(int64(v))})};wg.Wait()`},
		{"empty", `var a [0]int;for range a{wg.Go(add)};wg.Wait()`},
		{"unbalanced", `a:=[]int{1,2};wg.Add(3);for _,v:=range a{go func(){defer wg.Done();count.Add(int64(v))}()};wg.Wait()`},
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

// Before Go 1.22 the value variable could be shared by all launches.
// Passing it as an argument still evaluates a new scalar at each site.
func TestWorkerInputLegacyLoop(t *testing.T) {
	dir := setup(t)
	write(t, dir, "go.mod", "module example.org/check\ngo 1.21\n")
	const prefix = `package main
func send(c chan int,x int){c<-x}
func main(){
	c:=make(chan int,2)
	a:=[]int{1,41}
	for _,x:=range a{`
	const suffix = `}
	v:= <-c
	v+= <-c
	if v==42{println("ok")}
}`
	write(t, dir, "main.go", prefix+"go send(c,x)"+suffix)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", prefix+"go func(){c<-x}()"+suffix)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Fatalf("want capture rejection: %v %s", err, out)
	}
}

func TestWorkerRangeTail(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"receive", `for range 2{go w(c);<-c};println("pass")`},
		{"dynamic", `n:=size();if n>12{return};sum:=0;for i:=range n{go send(c,i);sum+=<-c};if sum==21{println("pass")}`},
		{"array", `a:=[3]int{2,8,32};sum:=0;for _,v:=range a{go send(c,v);sum+=<-c};if sum==42{println("pass")}`},
		{"closure", `sum:=0;for i:=range 7{go func(){c<-i}();sum+=<-c};if sum==21{println("pass")}`},
		{"break", `sum:=0;for i:=range 8{go send(c,i);sum+=<-c;if i==2{break}};go send(c,39);sum+=<-c;if sum==42{println("pass")}`},
		{"continue", `sum:=0;for i:=range 7{go send(c,i);n:=<-c;if i&1!=0{continue};sum+=n};if sum==12{println("pass")}`},
		{"mutation", `sum:=0;for i:=range 7{go send(c,i);i+=100;sum+=<-c};if sum==21{println("pass")}`},
		{"late reads", `sum:=0;for i:=range 7{go send(c,i);i=99;sum+=i};for range 7{sum+=<-c};if sum==714{println("pass")}`},
		{"conditional child exit", `sum:=0;for i:=range 17{go parent(c,i);sum+=<-c;if i&1!=0{sum+=<-c}};if sum==144{println("pass")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			extra := ""
			if tc.name == "conditional child exit" {
				extra = `import "runtime"
func stop(i int){if i&1==0{runtime.Goexit()}}
func child(c chan int,i int){c<-i;stop(i);c<-1}
func parent(c chan int,i int){go child(c,i)}
`
			}
			write(t, dir, "main.go", "package main\n"+extra+`
func w(c chan int){c<-1}
func send(c chan int,n int){c<-n}
//go:noinline
func size()int{return 7}
func main(){c:=make(chan int);`+tc.body+"}")
			checkProfiles(t, dir, "pass\n")
		})
	}
}

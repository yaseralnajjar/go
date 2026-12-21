// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/abi/ownershipabi"
	"strings"
	"testing"
)

func TestPackageInit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var a=b+1
var b=seed()
func seed()int{println("seed");return 1}
func init(){a++;println("leaf")}
func init(){a*=2}
func Get()int{return a}`)
	write(t, dir, "a/a.go", `package a
import "example.org/check/leaf"
var valid=leaf.Get()==6
func init(){if valid{println("a")}}`)
	write(t, dir, "b/b.go", `package b
import "example.org/check/leaf"
func init(){println("b")}
func Get()int{return leaf.Get()}`)
	write(t, dir, "main.go", `package main
import "example.org/check/b"
import _ "example.org/check/a"
type N int
func(n N) M()N{return n+1}
func f()N{return N(1).M()}
var x=N(1).M()
var y=f()
var n=b.Get()
func init(){n++;println("init")}
func main(){if n==7 && x==2 && y==2{println("pass")}}`)
	checkProfiles(t, dir, "seed\nleaf\na\nb\ninit\npass\n")
}

func TestPackageInitWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var n int
var f float32
func Float(){f++}
func init(){n=4}
func Get()int{return n}
func Set(){n++}`)
	const src = `package main
import "example.org/check/leaf"
var f float64
func main(){c:=make(chan int);go worker(c);c<-leaf.Get();y:=<-c;if y==4{println("pass")}}
`
	write(t, dir, "main.go", src+"func worker(c chan int){x:=<-c;c<-x}")
	checkProfiles(t, dir, "pass\n")
	for _, code := range []string{"c<-leaf.Get()", "leaf.Set();c<-4", "f++;c<-4", "leaf.Float();c<-4"} {
		write(t, dir, "main.go", src+"func worker(c chan int){<-c;"+code+"}")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches package state") {
				t.Fatalf("%s: %v\n%s", code, err, out)
			}
		}
	}
}

// The runtime dispatches these calls from the checked main stack. The
// largest initializer must fit, even if all the other targets are tiny.
func TestPackageInitStack(t *testing.T) {
	dir := setup(t)
	for _, width := range []int{1024, 4096, 65536, ownershipabi.MaxStackSize / 4} {
		src := strings.Replace(ownedStackFixture(5, width), "func main()", "func init()", 1)
		write(t, dir, "main.go", "package main\nfunc init(){}\n"+strings.TrimPrefix(src, "package main\n")+"\nfunc init(){print(\"\")}\nfunc main(){}")
		if width < ownershipabi.MaxStackSize/4 {
			checkProfiles(t, dir, "pass\n")
			continue
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, stackBudgetError("main")) || !strings.Contains(out, "calls main.init.") {
			t.Fatalf("expected stack diagnostic through initializer: %v\n%s", err, out)
		}
	}
}

const exportedState = `package leaf
type Count int
func(n Count) Add() Count{Total+=n;return Total}
type Options struct{ Limit Count; Ready bool; Ratio float64 }
func load()Count{println("load");return 39}
var Total=load()
var Active=true
var Current=Options{Total,Active,0.25}
func init(){Total++;Current.Limit++}
func Next()Count{Total++;return Total}
func Read()Options{return Current}
`

func TestPackageValues(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"initializer", `func initValue() int{return 5}
var X=initValue()
func main(){if X==5{println("ok")}}`},
		{"cross package", `import "example.org/check/leaf"
var Amount=leaf.Next()
func main(){
	if Amount!=41||leaf.Total!=41||!leaf.Active{return}
	leaf.Total++
	leaf.Active=false
	if leaf.Total==42&&!leaf.Active{println("ok")}
}`},
		{"record", `import "example.org/check/leaf"
func main(){
	old:=leaf.Current
	leaf.Current.Limit+=2
	leaf.Current.Ready=false
	leaf.Current.Ratio*=2
	now:=leaf.Read()
	if old.Limit==40&&old.Ready&&old.Ratio==0.25&&now.Limit==42&&!now.Ready&&now.Ratio==0.5{println("ok")}
}`},
		{"replacement", `import "example.org/check/leaf"
func main(){
	old:=leaf.Read()
	leaf.Current=leaf.Options{Limit:42,Ratio:1}
	if old.Ready&&!leaf.Current.Ready&&leaf.Current.Limit==42{println("ok")}
}`},
		{"copy before launch", `import "example.org/check/leaf"
func send(n int,c chan int){c<-n+2}
func main(){
	c:=make(chan int)
	go send(int(leaf.Current.Limit),c)
	leaf.Current.Limit=0
	v:=<-c
	if v==42&&leaf.Current.Limit==0{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", exportedState)
			write(t, dir, "main.go", "package main\n"+tc.source)
			want := "ok\n"
			if tc.name != "initializer" {
				want = "load\n" + want
			}
			checkProfiles(t, dir, want)
		})
	}
}

func TestRejectPackageAliases(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"scalar", `p:=&leaf.Total;*p++`},
		{"field", `p:=&leaf.Current.Limit;*p++`},
		{"whole", `p:=&leaf.Current;p.Ready=false`},
		{"argument", `inc(&leaf.Total)`},
		{"defer", `defer inc(&leaf.Current.Limit)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", exportedState)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inc(p *leaf.Count){*p++}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// Exporting a value permits importer writes. Require the link to rule
// those out, including writes through other packages and implicit stores.
func TestPublishedImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", exportedState)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func init(){leaf.Current.Limit++}
func Read() int {v:=leaf.Read();return int(v.Limit)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/leaf";"example.org/check/relay")
func worker(c chan int){
	if leaf.Active {c<-int(leaf.Total)+int(leaf.Current.Limit)+relay.Read()}
}
func main(){
	c:=make(chan int)
	go worker(c)
	println(<-c)
}`)
	checkProfiles(t, dir, "load\n122\n")
}

func TestRejectPackageWorker(t *testing.T) {
	for _, tc := range []struct{ name, worker, main string }{
		{"read", `c<-int(leaf.Total)`, `leaf.Total++`},
		{"write", `leaf.Total++;c<-1`, ""},
		{"field read", `c<-int(leaf.Current.Limit)`, `leaf.Current.Ready=false`},
		{"field write", `leaf.Current.Ready=false;c<-1`, ""},
		{"through call", `c<-int(leaf.Next())`, ""},
		{"through method", `c<-int(leaf.Count(1).Add())`, ""},
		{"through copy", `v:=leaf.Read();c<-int(v.Limit)`, `leaf.Current.Limit++`},
		{"mixed", `c<-int(leaf.Total+leaf.Current.Limit)`, `leaf.Next()`},
		{"same body", `x:=leaf.Total;leaf.Total=2;c<-int(x)`, ""},
		{"receive", `c<-int(leaf.Total)`, `d:=make(chan leaf.Count,1);d<-3;leaf.Total=<-d`},
		{"range", `c<-int(leaf.Total)`, `for leaf.Total=range leaf.Count(2){}`},
		{"sibling package", `c<-int(leaf.Current.Limit)`, `relay.Change()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", exportedState)
			var extra string
			if tc.name == "sibling package" {
				write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Change(){leaf.Current.Ready=false}`)
				extra = "import \"example.org/check/relay\""
			}
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+extra+`
func w(c chan int){`+tc.worker+`}
func main(){c:=make(chan int);go w(c);`+tc.main+`; <-c}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches package state") {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
			}
		})
	}
}

// An importer can access exported state without the lock in its defining
// package. Neither package may certify its own lock as the unique guard.
func TestPackageSynchronization(t *testing.T) {
	for _, tc := range []struct{ name, leaf, src string }{
		{"local guard", "var Total int", `import "sync"
var mu sync.Mutex
var Value int
func main(){mu.Lock();Value++;mu.Unlock()}`},
		{"imported guard", "var Total int", `import ("sync";"example.org/check/leaf")
var mu sync.Mutex
func main(){mu.Lock();leaf.Total++;mu.Unlock()}`},
		{"exported atomic", "var Total uint64", `import ("sync/atomic";"example.org/check/leaf")
func main(){atomic.AddUint64(&leaf.Total,1)}`},
		{"mutex", `import "sync";var Lock sync.Mutex`, `import "example.org/check/leaf"
func main(){leaf.Lock.Lock();leaf.Lock.Unlock()}`},
		{"wait group", `import "sync";var Group sync.WaitGroup`, `import "example.org/check/leaf"
func main(){leaf.Group.Wait()}`},
		{"typed atomic", `import "sync/atomic";var Counter atomic.Int64`, `import "example.org/check/leaf"
func main(){leaf.Counter.Add(1)}`},
		{"implicit address", `type N int;func (n *N) Inc(){*n++};var Value N`, `import "example.org/check/leaf"
func main(){leaf.Value.Inc()}`},
		{"indirect worker", `var Value int;func read()int{return Value};func Copy()int{return read()}`, `import "example.org/check/leaf"
func main(){c:=make(chan int);go func(){c<-leaf.Copy()}();leaf.Value++;<-c}`},
		{"literal worker", `var Value int`, `import "example.org/check/leaf"
func main(){c:=make(chan int);go func(){c<-leaf.Value}();leaf.Value++;<-c}`},
		{"initializer pointer", `type Config struct{Alias *int};var Current Config`, `import "example.org/check/leaf"
func main(){_=leaf.Current.Alias}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", "package leaf\n"+tc.leaf)
			write(t, dir, "main.go", "package main\n"+tc.src)
			rejectProfiles(t, dir)
		})
	}
}

func TestPackageNestedRecord(t *testing.T) {
	const leaf = `package leaf
type Row struct { Data [2]uint16; Ready bool }
type Grid struct{ Rows [2]Row }
var State=Grid{Rows:[2]Row{{Data:[2]uint16{40,7},Ready:true}}}
func Read()Grid{return State}
`
	for _, tc := range []struct{ name, body, want string }{
		{"snapshot", `old:=leaf.State
leaf.State.Rows[0].Data[0]+=2
now:=leaf.Read()
if old.Rows[0].Data[0]==40&&now.Rows[0].Data[0]==42&&now.Rows[0].Ready{println("ok")}`, "ok\n"},
		{"replace", `old:=leaf.Read()
leaf.State.Rows[1]=old.Rows[0]
leaf.State.Rows[0].Data=[2]uint16{10,20}
if leaf.State.Rows[1].Data[1]==7&&leaf.State.Rows[0].Data[1]==20{println("ok")}`, "ok\n"},
		{"view", `a:=leaf.State.Rows[0].Data[:];a[0]++`, ""},
		{"address", `p:=&leaf.State.Rows[0].Data[0];*p++`, ""},
		{"worker", `c:=make(chan int);go func(){c<-int(leaf.State.Rows[0].Data[0])}();println(<-c)`, "40\n"},
		{"worker copy", `c:=make(chan int);go func(){x:=leaf.Read();c<-int(x.Rows[0].Data[0])}();println(<-c)`, "40\n"},
		{"worker sibling write", `c:=make(chan int);go func(){x:=leaf.Read();c<-int(x.Rows[0].Data[0])}();leaf.State.Rows[1].Ready=true;<-c`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", leaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+"}")
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

func TestPackageRecordReject(t *testing.T) {
	for _, tc := range []struct{ name, decl string }{
		{"mutex", `import "sync";type R struct { Locks [2]sync.Mutex }`},
		{"wait group", `import "sync";type R struct { Group sync.WaitGroup }`},
		{"atomic", `import "sync/atomic";type R struct { A [2]atomic.Int64 }`},
		{"zero size", `type R struct { Tag struct{}; N int }`},
		{"too large", `type R struct { Data [129]byte }`},
		{"pointer", `type R struct { Data [2]struct{P *int} }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.decl+"\nvar State R\nfunc main(){_=State}")
			rejectProfiles(t, dir)
		})
	}
}

func TestPackageArray(t *testing.T) {
	const leaf = `package leaf
type ID [16]byte
var Default=ID{0:1,15:42}
func Get()ID{return Default}
func Reset(){Default=ID{}}
`
	for _, tc := range []struct{ name, body, want string }{
		{"identity", `old:=leaf.Get()
if old!=leaf.Default{return}
leaf.Default[0]=2
changed:=leaf.Default
leaf.Reset()
if leaf.Default==(leaf.ID{})&&old[0]==1&&changed[0]==2&&changed[15]==42{println("ok")}`, "ok\n"},
		{"replacement", `leaf.Default=leaf.ID{3,5}
if leaf.Get()==(leaf.ID{3,5}){println("ok")}`, "ok\n"},
		{"address", `p:=&leaf.Default[15];*p++`, ""},
		{"slice", `a:=leaf.Default[:];a[0]++`, ""},
		{"worker", `c:=make(chan int);go func(){c<-int(leaf.Default[0])}();println(<-c)`, "1\n"},
		{"concurrent reset", `c:=make(chan int);go func(){c<-int(leaf.Default[0])}();leaf.Reset();<-c`, ""},
		{"worker reset", `c:=make(chan int);go func(){leaf.Reset();c<-1}();<-c`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", leaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){`+tc.body+"}")
			if tc.want == "" {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, tc.want)
			}
		})
	}
}

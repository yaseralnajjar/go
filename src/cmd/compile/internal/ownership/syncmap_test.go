// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestSyncMap(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"generations", `
m.Store("n", 0)
a, found := m.LoadOrStore("n", 33)
b, existed := m.Swap("n", 18)
changed := m.CompareAndSwap("n", 18, 42)
wrong := m.CompareAndDelete("n", 18)
c, had := m.LoadAndDelete("n")
d, present := m.Load("n")
println(found && a.(int)==0 && existed && b.(int)==0 && changed && !wrong && had && c.(int)==42 && d==nil && !present)`},
		{"types and clear", `
type ID int
m.Store(1, 42)
m.Store(ID(1), "ready")
a, ok := m.Load(1)
b, found := m.Load(ID(1))
m.Clear()
_, x := m.Load(1)
v, y := m.Load(ID(1))
println(ok && found && a.(int)==42 && b.(string)=="ready" && !x && !y && v==nil)`},
		{"conditional insert", `
a, old := m.LoadOrStore(true, "first")
b, found := m.LoadOrStore(true, "second")
println(!old && a!=nil && a.(string)=="first" && found && b.(string)=="first" && m.CompareAndDelete(true,"first"))`},
		{"empty", `
v, present := m.Load("key")
m.Delete("key")
m.Clear()
println(!present && v==nil)`},
		{"immutable", `
type entry struct { Value int }
m.Store(0, &entry{42})
v, _ := m.Load(0)
m.Delete(0)
println(v!=nil && v.(*entry).Value==42)`},
		{"handoff", `
x := new(int)
*x = 42
m.Store("id", x)
out := make(chan bool)
go func(){
    v, ok := m.LoadAndDelete("id")
    out <- ok && *v.(*int)==42
}()
println(<-out)`},
		{"fresh allocation", `
for i := range 1000 {
    x := new(int)
    *x = i
    m.Store(0, x)
}
v, ok := m.Load(0)
if !ok {return}
println(*v.(*int)==999)`},
		{"contended", `
m.Store(0, 0)
done := make(chan bool)
for range 4 {
    go func() {
        for range 5000 {
            for {
                v, ok := m.Load(0)
                if ok {
                    n := v.(int)
                    if m.CompareAndSwap(0, n, n+1) {break}
                }
            }
        }
        done <- true
    }()
}
for range 4 {<-done}
v, ok := m.Load(0)
println(ok && v.(int)==20000)`},
		{"single winner", `
out := make(chan int)
for range 8 {
    go func(){
        v, old := m.LoadOrStore("key", 42)
        n := 0
        if !old {n=v.(int)}
        out <- n
    }()
}
sum := 0
for range 8 {n:=<-out; sum+=n}
println(sum==42)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){
    var m sync.Map
`+tc.body+"\n}")
			checkProfiles(t, dir, "true\n")
		})
	}
}

func TestSyncMapReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `x:=new(int); y:=x; m.Store(1,x); *y=5`},
		{"write", `x:=new(int); m.Store(1,x); *x=5`},
		{"backedge", `x:=new(int); for i:=range 2{*x=i; m.Store(1,x)}`},
		{"capture", `x:=new(int); m.Store(1,x); go func(){*x=5}()`},
		{"replace", `m.Store(1,3); m.Store(1,true)`},
		{"identity", `x:=new(int); m.Store(1,x); println(m.CompareAndDelete(1,x))`},
		{"unguarded", `m.Store(1,42); v,_:=m.Load(1); println(v.(int))`},
		{"wrong edge", `m.Store(1,42); v,p:=m.Load(1); println(p || v.(int)==42)`},
		{"wrong type", `m.Store(1,42); v,p:=m.Load(1); println(p && v.(uint)==42)`},
		{"stale", `m.Store(1,42); v,p:=m.Load(1); p=true; println(p && v.(int)==42)`},
		{"writable", `x:=new(int); m.Store(1,x); v,p:=m.Load(1); if p{*v.(*int)=5}`},
		{"address", `type r struct{X int}; m.Store(1,&r{}); v,p:=m.Load(1); if p{x:=&v.(*r).X; *x=5}`},
		{"copy", `m.Store(0,0); n:=m; n.Delete(0)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){
    var m sync.Map
`+tc.body+"\n}")
			rejectProfilesWith(t, dir, "sync.Map")
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestAtomicValue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"

type Id int
var shared atomic.Value
var ref atomic.Pointer[int]
func latest()int{
 if snapshot:=shared.Load(); snapshot!=nil{return snapshot.(int)}
 return -1
}
func choose(n int)int{
 if n!=0 {shared.Store(42)}else{shared.Store(2)}
 return shared.Load().(int)
}
func main(){
 var empty atomic.Value
 var current atomic.Value
 ref.Store(new(9))
 println(empty.Load()==nil,latest())
 before,ok:=current.Load().(Id)
 println(before,ok,current.CompareAndSwap(nil,Id(0)))
 println(current.Load()!=nil,current.CompareAndSwap(nil,Id(4)))
 current.Store(Id(3))
 saved:=current.Load()
 old:=current.Swap(Id(7)).(Id)
 println(old,saved.(Id),current.Load().(Id),*ref.Load())
 println(choose(0),latest(),choose(1),latest())
}`)
	checkProfiles(t, dir, "true -1\n0 false true\ntrue false\n3 3 7 9\n2 2 42 42\n")
}

func TestAtomicValueDependency(t *testing.T) {
	dir := setup(t)
	write(t, dir, "state/state.go", `package state
import "sync/atomic"
type Entry struct{Key int; Data [2]int}
var current atomic.Value
func Put(k int){current.Store(Entry{k,[2]int{k+1,k+2}})}
func Current()int{
 a,_:=current.Load().(Entry)
 return a.Key
}
func Update(k int)bool{
 v,ok:=current.Load().(Entry)
 if !ok{return false}
 return current.CompareAndSwap(v,Entry{k,v.Data})
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/state"
func main(){
 println(state.Current(),state.Update(10))
 state.Put(2)
 println(state.Current(),state.Update(9),state.Current())
}`)
	checkProfiles(t, dir, "0 false\n2 true 9\n")
}

func TestAtomicValueOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"
var v atomic.Value
func update()int{
 before:=v.Load()
 if before!=nil{return before.(int)}
 v.Store(3)
 before=v.Load()
 return before.(int)
}
func main(){
 println(update(),update())
 if v.Load()==nil && v.Swap(15)!=nil {println("wrong")}
 println(v.CompareAndSwap(v.Swap(5).(int),v.Swap(3).(int)),v.Load().(int))
 var counter atomic.Value
 counter.CompareAndSwap(nil,9)
 println(counter.Load().(int))
}`)
	checkProfiles(t, dir, "3 3\ntrue 5\n9\n")
}

func TestAtomicValueConcurrent(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("sync";"sync/atomic")
type Entry struct{Key int; Pair [2]int}
type State struct{ Current atomic.Value; Group sync.WaitGroup }
func main(){
 var s State
 s.Current.Store(Entry{})
 for range 4{
  s.Group.Go(func(){for range 100{
   for {
    a:=s.Current.Load().(Entry)
    b:=Entry{a.Key+1,[2]int{a.Key+2,a.Key+3}}
    if s.Current.CompareAndSwap(a,b){break}
   }
  }})
 }
 s.Group.Wait()
 x:=s.Current.Load().(Entry)
 println(x.Key,x.Pair[0],x.Pair[1])
}`)
	checkProfiles(t, dir, "400 401 402\n")
}

func TestAtomicValueReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", `println(v.Load().(int))`},
		{"nil", `v.Store(nil)`},
		{"typed nil", `v.Store((*int)(nil))`},
		{"mixed", `v.Store(3);v.Swap(Id(3))`},
		{"wrong assertion", `v.Store(3);println(v.Load().(Id))`},
		{"wrong expectation", `v.Store(3);println(v.CompareAndSwap(Id(3),4))`},
		{"nested pointer", `v.Store(new(new(3)))`},
		{"address", `v.Store(1);p:=&v;println(p.Load().(int))`},
		{"copy", `v.Store(3);b:=v;println(b.Load().(int))`},
		{"reused declaration", `for range 2{var x atomic.Value;x.Store(1);println(x.Load().(int))};v.Store(2)`},
		{"unpublished arm", `var b bool;if b{v.Store(3)};println(v.Load().(int))`},
		{"zero iterations", `for i:=0;i<0;i++ {v.Store(i)};println(v.Load().(int))`},
		{"conditional replacement", `v.CompareAndSwap(3,4);println(v.Load().(int))`},
		{"argument", `v.Store(v.Load().(int))`},
		{"saved before store", `x:=v.Load();v.Store(2);println(x.(int))`},
		{"guarded other generation", `x:=v.Load();v.Store(2);if v.Load()!=nil{println(x.(int))}`},
		{"replacement reads old value", `x:=v.Load();v.Store(2);x=v.Swap(x.(int));println(x.(int))`},
		{"launch before store", `var w Group;w.Go(func(){println(v.Load().(int))});v.Store(42);w.Wait()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("sync"; "sync/atomic")
type Group = sync.WaitGroup
type Id int
func main(){
 var v atomic.Value
 `+tc.body+`
}`)
			rejectProfilesWith(t, dir, "atomic.Value")
		})
	}
}

func TestAtomicValueStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"

func main(){
 var v atomic.Value
 v.Store(0)
 first:=v.Load()
 sum:=0
 for i:=range 1000000{
  sum+=v.Swap(i+1).(int)
 }
 println(first.(int),sum,v.Load().(int))
}`)
	const want = "0 499999500000 1000000\n"
	checkProfiles(t, dir, want)
	checkNoAllocations(t, dir, []byte(want))
}

func TestAtomicValueEquality(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync/atomic"

type Record struct{ Tag byte; _ int; Sample [2]float64 }
func main(){
 var v atomic.Value
 var zero float64
 a:=Record{Tag:1,Sample:[2]float64{zero,5}}
 b:=Record{Tag:1,Sample:[2]float64{-zero,5}}
 nan:=Record{Tag:1,Sample:[2]float64{zero/zero,5}}
 v.Store(a)
 println(v.CompareAndSwap(b,nan),v.CompareAndSwap(nan,a))
}`)
	checkProfiles(t, dir, "true false\n")
}

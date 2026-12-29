// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestPublishedPointer(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"saved", `
v.Store(new(3))
before:=v.Load()
v.Store(new(4))
println(*before.(*int),*v.Load().(*int))`, "3 4\n"},
		{"typed", `
var p atomic.Pointer[int]
x:=new(3)
p.Store(x)
v.Store(p.Load())
t:=v.Load().(*int)
p.Store(new(3))
println(t==x,t==p.Load(),v.CompareAndSwap(p.Load(),new(4)))
p.Store(v.Load().(*int))
println(v.CompareAndSwap(p.Load(),new(6)),*v.Load().(*int),*p.Load())`, "true false false\ntrue 6 3\n"},
		{"order", `
v.Store(new(2))
before:=v.Swap(new(*v.Swap(new(7)).(*int)+1)).(*int)
println(*before,*v.Load().(*int))`, "7 3\n"},
		{"generation", `
v.Store(new(0))
first:=v.Load().(*int)
for range 100000 {
 for {
  old:=v.Load().(*int)
  if !v.CompareAndSwap(old,new(*old+1)){continue}
  break
 }
}
println(*first,*v.Load().(*int),first==v.Load().(*int))`, "0 100000 false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
func main(){
 var v atomic.Value
`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
			if tc.name == "generation" {
				checkNoAllocations(t, dir, []byte(tc.want))
			}
		})
	}
}

// Replacing a value by an equal one changes its identity. The old
// generation can be compared but must never be accepted as current.
func TestPublicationRetry(t *testing.T) {
	for _, tc := range []struct{ name, cell, load string }{
		{"pointer", "atomic.Pointer[Record]", "v.Load()"},
		{"value", "atomic.Value", "v.Load().(*Record)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
type Record struct{A,B int}
func main(){
 var v `+tc.cell+`
 v.Store(&Record{})
 first:=`+tc.load+`
 done:=make(chan int)
 for range 4{
  go func(){
   for range 64{
    for {
     prev:=`+tc.load+`
     if v.CompareAndSwap(prev,&Record{prev.A+1,prev.B+2}){break}
    }
   }
   done<-1
  }()
 }
 for range 4{<-done}
 r:=`+tc.load+`
 println(r.A,r.B,first==r)
}`)
			checkProfiles(t, dir, "256 512 false\n")
		})
	}
}

func TestPublishedPointerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "x:=new(3);v.Store(x);*x=4"},
		{"captured", "x:=new(3);v.Store(x);go func(){*x=4}()"},
		{"mutation", "v.Store(new(4));*v.Load().(*int)=5"},
		{"old generation", "v.Store(new(4));q:=v.Load().(*int);v.Store(new(4));*q=1"},
		{"borrow", "x:=42;v.Store(&x)"},
		{"interface nil", "v.Store(new(4));v.Store(nil)"},
		{"pointer nil", "v.Store(new(4));var x *int;v.Store(x)"},
		{"mixed", "v.Store(new(4));v.Store(4)"},
		{"wrong type", "v.Store(new(4));println(*v.Load().(*uint))"},
		{"before store", "old:=v.Load();v.Store(new(4));println(*old.(*int))"},
		{"conditional", "if enabled(){v.Store(new(4))};println(*v.Load().(*int))"},
		{"retry on success", "v.Store(new(0));for {if !v.CompareAndSwap(v.Load().(*int),new(1)){break}}"},
		{"outer retry", "v.Store(new(0));for enabled(){for {if v.CompareAndSwap(v.Load().(*int),new(1)){break}}}"},
		{"success can continue", "v.Store(new(0));for {if v.CompareAndSwap(v.Load().(*int),new(1)) && enabled(){break}}"},
		{"independent alias", "v.Store(new(0));for {x:=new(1);if v.CompareAndSwap(v.Load().(*int),x){break}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync/atomic"
func enabled()bool{return true}
func main(){
 var v atomic.Value
`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestVersionPublication(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"identity after join", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 p:=&Row{1,2}
 first:=p
 wg.Go(func(){
  mu.Lock()
  p=&Row{1,2}
  mu.Unlock()
 })
 wg.Wait()
 alias:=p
 println(p==first,p==alias,p.A,first.A)`, "false true 1 1\n"},
		{"reader", `
 var mu sync.RWMutex
 var wg sync.WaitGroup
 p:=&Row{5,6}
 first:=p
 for range 4{
  wg.Go(func(){
   for range 256{
    mu.RLock()
    prev:=p
    mu.RUnlock()
    if prev.B!=prev.A+1{println("bad")}
   }
  })
 }
 for range 1000{
  mu.Lock()
  p=&Row{p.B,p.B+1}
  mu.Unlock()
 }
 wg.Wait()
 println(first.A,p.A,p.B)`, "5 1005 1006\n"},
		{"writer", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 p:=new(Row)
 for range 4 {
  wg.Go(func(){
   for range 128{
    mu.Lock()
    old:=p
    next:=&Row{old.A+1,old.B+2}
    p=next
    mu.Unlock()
    if next.A!=old.A+1 || next.B!=old.B+2 {println("bad")}
   }
  })
 }
 wg.Wait()
 println(p.A,p.B)`, "512 1024\n"},
		{"generations", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 p:=new(3)
 first:=p
 for range 16{
  for range 4{wg.Go(func(){mu.Lock();p=new(*p+2);mu.Unlock()})}
  wg.Wait()
 }
 println(*first,*p)`, "3 131\n"},
		{"parent", `
 var mu sync.Mutex
 var wg sync.WaitGroup
 n:=0
 for range 4{wg.Go(func(){mu.Lock();n++;mu.Unlock()})}
 mu.Lock()
 n++
 mu.Unlock()
 wg.Wait()
 println(n)`, "5\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type Row struct{A,B int}
func main(){`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

// Neither allocation nor retention should grow with the number of
// replacements. The previous generation remains observable after a
// chain of copies and assignments through different roots.
func TestVersionStorage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Row struct{a [2]int}
var head=&Row{[2]int{0,1}}
var tail=new(Row)
func main(){
 first:=head
 for range 1000000{
  tail=head
  old:=tail
  head=&Row{[2]int{old.a[1],old.a[1]+1}}
 }
 println(first.a[0],tail.a[0],head.a[0])
}`)
	const want = "0 999999 1000000\n"
	checkProfiles(t, dir, want)
	checkNoAllocations(t, dir, []byte(want))
}

func TestVersionReject(t *testing.T) {
	const prefix = `package main
import "sync"
type Row struct{a [2]int}
func main(){
 var wg sync.WaitGroup
 var mu sync.RWMutex
 p:=&Row{[2]int{1,2}}
 old:=p
 q:=old
 wg.Go(func(){
 mu.Lock()
 p=&Row{[2]int{3,4}}
 mu.Unlock()
 })
 `
	for _, tc := range []struct{ name, body string }{
		{"unguarded read", "println(p.a[0]);wg.Wait()"},
		{"unguarded write", "p=new(Row);wg.Wait()"},
		{"read lock write", "mu.RLock();p=new(Row);mu.RUnlock();wg.Wait()"},
		{"wrong lock", "var other sync.Mutex;other.Lock();p=new(Row);other.Unlock();wg.Wait()"},
		{"nested mutation", "wg.Wait();q.a[0]++;println(old.a[0])"},
		{"array slice", "wg.Wait();s:=q.a[:];s[0]++;println(old.a[0])"},
		{"field address", "wg.Wait();r:=&q.a[0];*r=8;println(old.a[0])"},
		{"identity before join", "println(p==q);wg.Wait()"},
		{"nil store", "wg.Wait();p=nil"},
		{"hidden mutation", "wg.Wait();q.a[0],q.a[1]=3,4;println(old.a[0])"},
		{"capture outside group", "wg.Wait();defer func(){println(q.a[0])}()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.body+";println(q.a[0])}")
			rejectProfiles(t, dir)
		})
	}
}

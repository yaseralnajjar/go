// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const sharedGraphSource = `package leaf
type Counts struct { Total, Written int }
type State struct { Counters *Counts; Bytes *int }
type Pair struct { A, B *State }
type Link struct { Value *int; Next *Link }
type Box[T any] struct { Parent *int; Total *T }
func New[T ~int](parent *int, v T)*Box[T]{
 return &Box[T]{Parent:parent,Total:new(v)}
}
`

func TestSharedRecordPaths(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"diamond", `
 s:=&leaf.State{Counters:new(leaf.Counts),Bytes:new(2)}
 g:=&leaf.Pair{A:s,B:s}
 for range 8 {wg.Go(func(){mu.Lock();g.A.Counters.Total++;*g.B.Bytes++;mu.Unlock()})}
 wg.Wait()
 println(g.B.Counters.Total,*g.A.Bytes)`, "8 10\n"},
		{"chain", `
 a:=&leaf.Link{Value:new(1)}
 b:=&leaf.Link{Value:new(2), Next:a}
 g:=&leaf.Link{Value:new(3), Next:b}
 for range 8 {wg.Go(func(){mu.Lock();*g.Next.Next.Value++;*g.Next.Value++;*g.Value++;mu.Unlock()})}
 wg.Wait()
 println(*g.Value,*b.Value,*a.Value)`, "11 10 9\n"},
		{"indexed", `
 c:=new(leaf.Counts)
 a:=[4]leaf.State{2:{Counters:c}, {Counters:c}}
 for range 8 {wg.Go(func(){mu.Lock();a[2].Counters.Written++;a[3].Counters.Written++;mu.Unlock()})}
 wg.Wait()
 println(c.Written)`, "16\n"},
		{"generic", `
 c:=new(int)
 b:=leaf.New(c,2)
 for range 8 {wg.Go(func(){mu.Lock();*b.Parent++;*b.Total++;mu.Unlock()})}
 wg.Wait()
 println(*c,*b.Total)`, "8 10\n"},
		{"snapshot", `
 a:=new([8]int)
 i:=2
 if flag(){i=4}
 s:=&leaf.State{Bytes:&a[i]}
 i=0
 for range 8 {wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})}
 wg.Wait()
 println(a[4],a[i])`, "8 0\n"},
		{"descendants", `
 c:=new(leaf.Counts)
 s:=&leaf.State{Counters:c,Bytes:&c.Total}
 for range 8 {wg.Go(func(){wg.Go(func(){mu.Lock();s.Counters.Total++;*s.Bytes++;mu.Unlock()})})}
 wg.Wait()
 println(c.Total,*s.Bytes)`, "16 16\n"},
		{"separate guards", `
 var other sync.Mutex
 c:=new(leaf.Counts)
 s:=leaf.State{Bytes:&c.Total,Counters:c}
 for range 16 {
  wg.Go(func(){mu.Lock();*s.Bytes++;mu.Unlock()})
  wg.Go(func(){other.Lock();s.Counters.Written++;other.Unlock()})
 }
 wg.Wait()
 println(c.Total,c.Written)`, "16 16\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedGraphSource)
			write(t, dir, "main.go", `package main
import("sync";"example.org/check/leaf")
func flag()bool{return true}
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestSharedRecordReject(t *testing.T) {
	const start = `package main
import("sync";"example.org/check/leaf")
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 c:=new(leaf.Counts)
 s:=&leaf.State{Counters:c,Bytes:&c.Total}
 p:=&leaf.Pair{A:s,B:s}
`
	const writeA = "wg.Go(func(){mu.Lock();*p.A.Bytes++;mu.Unlock()});"
	for _, tc := range []struct{ name, body string }{
		{"read before join", writeA + "println(p.B.Counters.Total);wg.Wait()"},
		{"write before join", writeA + "c.Total=4;wg.Wait()"},
		{"unjoined", writeA + "println(*s.Bytes)"},
		{"late unguarded access", writeA + "wg.Go(func(){p.B.Counters.Total++});wg.Wait()"},
		{"interleaved guards", "var other sync.Mutex;for range 4{" + writeA + "wg.Go(func(){other.Lock();p.B.Counters.Total++;other.Unlock()})};wg.Wait()"},
		{"different guards", writeA + "var other sync.Mutex;wg.Go(func(){other.Lock();p.B.Counters.Total++;other.Unlock()});wg.Wait()"},
		{"rebind leaf", writeA + "wg.Wait();s.Bytes=new(int);println(*p.B.Bytes)"},
		{"rebind link", writeA + "p.B=&leaf.State{};wg.Wait()"},
		{"replace record", writeA + "*s=leaf.State{};wg.Wait()"},
		{"observe link", writeA + "wg.Wait();println(p.A==p.B)"},
		{"take address", writeA + "wg.Wait();q:=&p.A.Bytes;println(**q)"},
		{"uninitialized", "q:=&leaf.Pair{A:s};" + writeA + "wg.Go(func(){mu.Lock();*q.B.Bytes++;mu.Unlock()});wg.Wait()"},
		{"retained closure", "defer func(){println(*p.A.Bytes)}();" + writeA + "wg.Wait()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sharedGraphSource)
			write(t, dir, "main.go", start+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

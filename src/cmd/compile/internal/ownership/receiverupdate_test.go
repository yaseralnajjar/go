// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestChannelGenerations(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"private", `
func main(){
    a:=make(chan int)
    b:=a
    close(a)
    a=make(chan int,0)
    v,ok:=<-b
    close(a)
    <-a
    println(v,ok,len(a),cap(b),a==b,a!=b,a==a,a!=nil,nil==b)
}`, "0 false 0 0 false true true true false"},
		{"copies", `
func main(){
    a:=make(chan int,1)
    b:=make(chan int,1)
    a<-17
    b<-25
    first:=a
    a,b=b,a
    println(first==b,first!=a,<-a,<-b)
}`, "true true 25 17"},
		{"nested", `
type queue struct { items chan int }
func(q *queue) replace(v int){ close(q.items); q.items=make(chan int,1); q.items<-v }
func(q *queue) reset(v int){q.replace(v)}
func main(){
    first:=make(chan int,1)
    q:=&queue{items:first}
    q.reset(3)
    second:=q.items
    q.reset(9)
    v,ok:=<-first
    println(v,ok,<-second,<-q.items,first!=second,second!=q.items)
}`, "0 false 3 9 true true"},
		{"protected", `
import "sync"
type counter struct {mu sync.Mutex; version int; changed chan struct{}}
func(c *counter) advance(n int) {
    c.mu.Lock()
    defer c.mu.Unlock()
    c.version+=n
    close(c.changed)
    c.changed=make(chan struct{})
}
func(c *counter) read()int{c.mu.Lock();defer c.mu.Unlock();return c.version}
func main(){
    c:=&counter{changed:make(chan struct{})}
    a:=c.changed
    c.advance(1)
    b:=c.changed
    c.advance(2)
    <-a
    <-b
    println(c.read(),a!=b,b!=c.changed)
}`, "3 true true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestChannelGenerationImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "event/event.go", `package event
import "sync"
type State struct { mu sync.Mutex; Changed chan struct{} }
func (s *State) Publish(){
    s.mu.Lock()
    defer s.mu.Unlock()
    close(s.Changed)
    s.Changed=make(chan struct{})
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/event"
func main(){
    a:=&event.State{Changed:make(chan struct{})}
    b:=&event.State{Changed:make(chan struct{})}
    first:=a.Changed
    other:=b.Changed
    a.Publish()
    <-first
    println(other==b.Changed,a.Changed!=first)
    b.Publish()
    <-other
    println(other!=b.Changed)
}`)
	checkProfiles(t, dir, "true true\ntrue\n")
}

func TestChannelGenerationReject(t *testing.T) {
	for _, tc := range []struct{ name, method, body string }{
		{"stale send", "close(q.ch);q.ch=make(chan int,1)", "old:=q.ch;q.update();old<-42"},
		{"stale close", "close(q.ch);q.ch=make(chan int,1)", "old:=q.ch;q.update();close(old)"},
		{"worker read", "close(q.ch);q.ch=make(chan int,1)", "go q.wait();q.update()"},
		{"worker store", "q.ch=make(chan int,1)", "go q.update();close(q.ch)"},
		{"branch", "q.ch=make(chan int,1)", "if flag(){q.update()};close(q.ch)"},
		{"cycle", "q.ch=make(chan int,1);q.update()", "q.update()"},
		{"deferred receive", "q.mu.Lock();defer q.mu.Unlock();<-q.ch;q.ch=make(chan int,1)", "q.update()"},
		{"wrong unlock", "q.mu.Lock();defer q.other.Unlock();close(q.ch);q.ch=make(chan int,1)", "q.update()"},
		{"release gap", "q.mu.Lock();defer q.mu.Unlock();q.mu.Unlock();q.ch=make(chan int,1);q.mu.Lock()", "q.update()"},
		{"conflicting generations", "close(q.ch);q.ch=make(chan int,1)", "old:=q.ch;q.update();if flag(){old=q.ch};println(old==q.ch)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type queue struct{mu,other sync.Mutex;ch chan int}
func(q *queue) wait(){<-q.ch}
func(q *queue) update(){`+tc.method+`}
func flag()bool{return true}
func main(){q:=&queue{ch:make(chan int,1)};`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

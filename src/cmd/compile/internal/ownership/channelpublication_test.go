// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Each read fixes a handle at the lock boundary. In particular a
// replacement cannot redirect a pending receive or a later send.
func TestChannelPublication(t *testing.T) {
	for _, tc := range []struct{ name, program string }{
		{"rotate", `package main
import ("sync";"context";"time")
type state struct{ mu sync.Mutex; seen chan struct{}; value int }
func(s *state) observe(p context.Context,started chan<-bool) int {
 c,cancel:=context.WithTimeout(p,time.Second);defer cancel()
 s.mu.Lock(); changed:=s.seen;s.mu.Unlock()
 started<-true
 select{ case <-changed: s.mu.Lock();v:=s.value;s.mu.Unlock();return v
 case <-c.Done():return -1 }
}
func(s *state) publish(v int){s.mu.Lock();s.value=v;close(s.seen);s.seen=make(chan struct{});s.mu.Unlock()}
func main(){p,stop:=context.WithCancel(context.Background());defer stop()
s:=&state{seen:make(chan struct{})}
started:=make(chan bool);result:=make(chan int)
for range 8{go func(){result<-s.observe(p,started)}()}
for range 8{<-started}
s.publish(42)
sum:=0
for range 8{v:=<-result;sum+=v}
println(sum==336)}`},
		{"wait", `package main
import "sync"
type state struct{mu sync.Mutex;seen chan struct{}}
func(s *state) publish(){s.mu.Lock();close(s.seen);s.seen=make(chan struct{});s.mu.Unlock()}
func main(){
 s:=&state{seen:make(chan struct{})}
 ready:=make(chan bool);next:=make(chan bool);ok:=make(chan bool)
 go func(){
 s.mu.Lock();a:=s.seen;s.mu.Unlock();ready<-true
 <-next
 s.mu.Lock();b:=s.seen;s.mu.Unlock()
 <-a
 select{case <-b:ok<-false;default:ok<-true}
 <-b
 ok<-true
 }()
 <-ready;s.publish();next<-true
 a:=<-ok;s.publish();b:=<-ok
 println(a&&b)
}`},
		{"send", `package main
import "sync"
type state struct{mu sync.RWMutex; current chan int}
func main(){
 a:=make(chan int,1);b:=make(chan int,1)
 s:=&state{current:a}
 done:=make(chan bool)
 go func(){
  ok:=true
  for i:=range 64{
   s.mu.RLock();saved:=s.current;s.mu.RUnlock()
   s.mu.Lock()
   if i%2==0{s.current=b}else{s.current=a}
   s.mu.Unlock()
   select{case saved<-i:default:ok=false}
   select{case saved<-1:ok=false;default:}
   if i%2==0{
    select{case <-b:ok=false;default:}
    v:=<-a
    if v!=i{ok=false}
   }else{
    select{case <-a:ok=false;default:}
    v:=<-b
    if v!=i{ok=false}
   }
  }
  done<-ok
 }()
 println(<-done)
}`},
		{"exchange", `package main
import "sync"
type state struct{mu sync.RWMutex; current chan int}
func main(){
 a:=make(chan int,1);b:=make(chan int,1)
 s:=&state{current:make(chan int,1)}
 ready:=make(chan bool);ack:=make(chan bool);done:=make(chan int)
 go func(){
 for i:=range 64{
  s.mu.Lock()
  if i%2==0{s.current=a}else{s.current=b}
  s.mu.Unlock()
  ready<-true
  <-ack
 }
 }()
 go func(){
  sum:=0
  for range 64{
   <-ready
   s.mu.RLock()
   ch:=s.current
   s.mu.RUnlock()
   v:=<-ch
   sum+=v
   ack<-true
  }
  done<-sum
 }()
 for range 32{a<-1;b<-2}
 println(<-done==96)
}`},
		{"payload", `package main
import "sync"
type state struct{mu sync.Mutex;data chan int}
func(s *state) replace(){s.mu.Lock();s.data=make(chan int,1);s.mu.Unlock()}
func main(){s:=&state{data:make(chan int,1)}
s.data<-11
ready:=make(chan bool);next:=make(chan bool);result:=make(chan int)
go func(){s.mu.Lock();x:=s.data;s.mu.Unlock();ready<-true;<-next
s.mu.Lock();y:=s.data;s.mu.Unlock();a:=<-x;b:=<-y;result<-a+b}()
<-ready;s.replace();s.data<-31;next<-true;println(<-result==42)
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.program)
			checkProfiles(t, dir, "true\n")
		})
	}
}

func TestChannelPublicationReject(t *testing.T) {
	const read = "s.mu.Lock(); x:=s.current; s.mu.Unlock(); <-x"
	const store = "s.mu.Lock(); s.current=b; s.mu.Unlock()"
	const stable = "requires a stable entry handle"
	for _, tc := range []struct{ name, reader, writer, want string }{
		{"unlockedRead", "x:=s.current; <-x", store, "critical section"},
		{"unlockedStore", read, "s.current=b", "critical section"},
		{"sameHandle", "x:=s.current; <-x", "s.mu.Lock(); s.current=a; s.mu.Unlock()", "critical section"},
		{"differentLock", "s.other.Lock(); x:=s.current; s.other.Unlock(); <-x", store, "critical section"},
		{"indirect", read, "s.mu.Lock(); ptr:=&s.current; *ptr=b; s.mu.Unlock()", "remain immutable"},
		{"loop", read, "for range 2 {s.mu.Lock(); s.current=make(chan int); s.mu.Unlock()}", stable},
		{"effect", read, "s.mu.Lock(); s.current=make(chan int, count()); s.mu.Unlock()", stable},
		{"escape", "s.mu.Lock(); x:=s.current; s.mu.Unlock(); println(x)", store, "requires a checked operation"},
		{"reassigned", read, "b=make(chan int);" + store, stable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type state struct { mu, other sync.Mutex; current chan int }
func count() int { println("effect"); return 1 }
func main(){
 a:=make(chan int)
 b:=make(chan int)
 s:=&state{current:a}
 go func(){`+tc.reader+`}()
 `+tc.writer+`
 close(b)
}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

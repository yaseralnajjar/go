// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Replacing the head must leave existing readers with the original
// object, even when two nodes have identical payloads.
func TestSnapshotHistory(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"deep", `package main
import ("sync")
type item struct{version int;next *item}
type registry struct{mu sync.Mutex;root *item}
func(r *registry) get()*item{r.mu.Lock();defer r.mu.Unlock();return r.root}
func(r *registry) push(i int){r.mu.Lock();r.root=&item{version:i,next:r.root};r.mu.Unlock()}
func main(){r:=new(registry);r.push(38);r.push(39);r.push(1)
started:=make(chan bool);resume:=make(chan bool);done:=make(chan bool)
go func(){old:=r.get();started<-true;<-resume;now:=r.get();done<-old==now.next && old.next.version==39 && now.next.next.version==39 && old.next.next.version==38 && old.next.next.next==nil && now.next.next==old.next}()
<-started;r.push(42);resume<-true;println(<-done)}`},
		{"direct", `package main
import ("sync")
type item struct{version int;next *item}
type registry struct{mu sync.Mutex;root *item}
func main(){r:=new(registry);r.mu.Lock();r.root=&item{version:1,next:r.root};r.mu.Unlock()
started:=make(chan bool);resume:=make(chan bool);done:=make(chan bool)
go func(){r.mu.Lock();old:=r.root;r.mu.Unlock();started<-true;<-resume;r.mu.Lock();now:=r.root;r.mu.Unlock();done<-old==now.next&&old.version==1&&now.version==42}()
<-started;r.mu.Lock();r.root=&item{version:42,next:r.root};r.mu.Unlock();resume<-true;println(<-done)}`},
		{"same", `package main
import ("sync")
type item struct{version int;next *item}
type registry struct{mu sync.Mutex;root *item}
func(r *registry) get()*item{r.mu.Lock();defer r.mu.Unlock();return r.root}
func(r *registry) push(i int){r.mu.Lock();r.root=&item{version:i,next:r.root};r.mu.Unlock()}
func main(){r:=new(registry);r.push(1)
started:=make(chan bool);resume:=make(chan bool);done:=make(chan bool)
go func(){old:=r.get();started<-true;<-resume;now:=r.get();done<-old!=now && old==now.next && old.version==now.version}()
<-started;r.push(1);resume<-true;println(<-done)}`},
		{"branch", `package main
import ("sync")
type item struct{version int;next,prev *item}
type registry struct{mu sync.Mutex;root *item}
func(r *registry) get()*item{r.mu.Lock();defer r.mu.Unlock();return r.root}
func(r *registry) push(i int){r.mu.Lock();r.root=&item{version:i,next:r.root,prev:r.root};r.mu.Unlock()}
func main(){r:=new(registry);r.push(1)
started:=make(chan bool);resume:=make(chan bool);done:=make(chan bool)
go func(){old:=r.get();started<-true;<-resume;now:=r.get();done<-old==now.next&&now.prev==old&&old.next==nil&&old.prev==nil}()
<-started;r.push(42);resume<-true;println(<-done)}`},
		{"sequence", `package main
import "sync"
type item struct { n int; prior *item }
type ledger struct { mu sync.RWMutex; current *item }
func (l *ledger) set(n int) {l.mu.Lock();defer l.mu.Unlock();l.current=&item{n:n,prior:l.current}}
func (l *ledger) load() *item {l.mu.RLock();defer l.mu.RUnlock();return l.current}
func main(){
 l:=new(ledger)
 l.set(0)
 l.set(1)
 tick:=make(chan int)
 ack:=make(chan bool)
 done:=make(chan bool)
 go func(){
  for i:=range 4096{
   v:=i+2
   l.set(v)
   tick<-v
   <-ack
  }
 }()
 go func(){
  ok:=true
  for range 4096{
   v:=<-tick
   x:=l.load()
   if x==nil || x.n!=v || x.prior==nil || x.prior.n!=v-1 {ok=false}
   ack<-true
  }
  done<-ok
 }()
 println(<-done)
}`},
		{"parallel", `package main
import "sync"
type config struct{version, checksum int}
type service struct{ mu sync.RWMutex; active *config }
func(s *service) update(n int) {s.mu.Lock();s.active=&config{version:n,checksum:n+1};s.mu.Unlock()}
func(s *service) load()*config{s.mu.RLock();defer s.mu.RUnlock();return s.active}
func main(){
 s:=new(service)
 s.update(0)
 done:=make(chan bool,8)
 for range 4 {go func(){
  for i:=range 4096{s.update(i)}
  done<-true
 }()}
 for range 4 {go func(){
  ok:=true
  for range 4096{
   saved:=s.load()
   other:=s.load()
   if saved.version+1!=saved.checksum||other.version+1!=other.checksum{ok=false}
  }
  done<-ok
 }()}
 ok:=true
 for range 8{v:=<-done;if !v{ok=false}}
 println(ok)
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", tc.source)
			checkProfiles(t, dir, "true\n")
		})
	}
}

func TestSnapshotHistoryReject(t *testing.T) {
	const read = "x:=s.load();"
	const set = "s.set(1)"
	const init = "s.set(0);"
	for _, tc := range []struct{ name, start, writer, reader, want string }{
		{"nil", "", set, read + "println(x.n)", "nil link"},
		{"missing", init, set, read + "println(x.prev.n)", "nil link"},
		{"reset", init + set, "s.mu.Lock();s.head=&item{};s.mu.Unlock()", read + "println(x.prev.n)", "nil link"},
		{"mutation", init, set, read + "x.n++", "remain immutable"},
		{"address", init + set, set, read + "p:=&x.prev.n;*p=3", "remain immutable"},
		{"repeated", init, "for range 3{s.set(4)}", read + "println(x==x.prev)", "distinct identities"},
		{"escape", init, set, read + "println(x)", "cannot establish a lifetime"},
		{"unlocked", init, set, "x:=s.head;println(x.n)", "critical section"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type item struct{n int;prev *item}
type state struct{mu sync.Mutex;head *item}
func(s *state) set(n int){s.mu.Lock();s.head=&item{n:n,prev:s.head};s.mu.Unlock()}
func(s *state) load()*item{s.mu.Lock();defer s.mu.Unlock();return s.head}
func main(){
 s:=new(state)
 `+tc.start+`
 done:=make(chan bool)
 go func(){
  `+tc.reader+`
  done<-true
 }()
 `+tc.writer+`
 <-done
}`)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

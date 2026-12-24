// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSyncRecords(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"factory", `
type state struct{ mu sync.Mutex; n int }
func main(){
	s:=new(state)
	var wg sync.WaitGroup
	for range 32{wg.Go(func(){s.mu.Lock();s.n++;s.mu.Unlock()})}
	wg.Wait()
	println(s.n)
}`, "32"},
		{"pointer literal", `
type counter struct{ mu sync.Mutex; n int }
func main(){
	c:=&counter{n:10}
	var w sync.WaitGroup
	for range 8 {w.Go(func(){c.mu.Lock();c.n++;c.mu.Unlock()})}
	w.Wait()
	println(c.n)
}`, "18"},
		{"order", `
type pair struct { a,b,unused int; mu sync.Mutex }
func next(x *int)int{*x++;return *x}
func main(){
	i:=0
	a:=pair{b:next(&i),unused:next(&i),a:next(&i)}
	b:=pair{a:a.b,b:a.a}
	b.mu.Lock()
	b.a++
	b.mu.Unlock()
	println(i,b.a,b.b)
}`, "3 2 3"},
		{"notify", `
type service struct { mu sync.Mutex; count int; changed chan int }
func main(){
	s:=&service{changed:make(chan int)}
	s.mu.Lock()
	s.count++
	s.mu.Unlock()
	go func(){s.changed<-7}()
	x:=<-s.changed
	println(x,s.count)
}`, "7 1"},
		{"package", `
type counter struct { mu sync.Mutex; requests, bytes int }
var state counter
func add(n int) { state.mu.Lock(); state.requests++; state.bytes += n; state.mu.Unlock() }
func total() int { state.mu.Lock(); defer state.mu.Unlock(); return state.bytes }
func main() {
	var wg sync.WaitGroup
	for i:=range 16 { wg.Go(func(){ add(i) }) }
	wg.Wait()
	println(total())
}`, "120"},
		{"joined", `
type state struct { mu sync.RWMutex; count int; group sync.WaitGroup }
func main(){
	var s state
	for range 32 {
		s.group.Go(func(){ s.mu.Lock(); s.count++; s.mu.Unlock() })
	}
	s.group.Wait()
	println(s.count)
}`, "32"},
		{"nested", `
type pair struct{ mu sync.Mutex; v int }
type shard struct{ slots [2]pair }
func main(){
	var s shard
	var w sync.WaitGroup
	for range 16 {
		w.Go(func(){ s.slots[1].mu.Lock();s.slots[1].v++;s.slots[1].mu.Unlock() })
		w.Go(func(){ s.slots[0].mu.Lock();s.slots[0].v+=2;s.slots[0].mu.Unlock() })
	}
	w.Wait()
	println(s.slots[1].v,s.slots[0].v)
}`, "16 32"},
		{"once", `
type config struct { once sync.Once; version int }
func main() {
	var s config
	var w sync.WaitGroup
	for range 16 { w.Go(func(){ s.once.Do(func(){ s.version++ }) }) }
	w.Wait()
	println(s.version)
}`, "1"},
		{"atomic", `
import "sync/atomic"
type counter struct{ n atomic.Int64 }
func main(){
	var a,b counter
	var wg sync.WaitGroup
	for range 16{wg.Go(func(){a.n.Add(2); b.n.Add(1)})}
	wg.Wait()
	println(a.n.Load(), b.n.Load())
}`, "32 16"},
		{"embedded", `
type record struct{sync.Mutex; v int}
var r record
func main(){r.Lock();r.v++;n:=r.v;r.Unlock();println(n)}`, "1"},
		{"shared data", `
type totals struct{ requests, bytes int }
var data struct{ mu sync.Mutex; totals totals }
func main(){
	data.mu.Lock()
	data.totals=totals{1,12}
	data.totals.bytes++
	v:=data.totals
	data.mu.Unlock()
	println(v.requests,v.bytes)
}`, "1 13"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nimport \"sync\"\n"+tc.source)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

// A call from another package cannot bypass the original guard
// when dependencies are selected or calls are inlined.
func TestSyncRecordImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "metrics/metrics.go", `package metrics
import "sync"
var counters struct{
	mu sync.RWMutex
	requests, bytes int
}
func Add(n int){
	counters.mu.Lock()
	counters.requests++
	counters.bytes+=n
	counters.mu.Unlock()
}
func Total()int{
	counters.mu.RLock()
	defer counters.mu.RUnlock()
	return counters.bytes
}
func Count()int{
	counters.mu.RLock()
	n:=counters.requests
	counters.mu.RUnlock()
	return n
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/metrics"
func handle(c chan int,n int){
	metrics.Add(n)
	c<-n
}
func dispatch(c chan int,n int){
	for i:=range n {go handle(c,i)}
}
func main(){
	c:=make(chan int)
	go dispatch(c,256)
	for range 256 {<-c}
	println(metrics.Count(),metrics.Total())
}`)
	checkProfiles(t, dir, "256 32640\n")
}

func TestSyncRecordConflicts(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"copy pointer", "x:=new(state);p:=x;p.mu.Lock();x.n++;x.mu.Unlock()"},
		{"pointer overwrite", "x:=new(state);x.mu.Lock();x=new(state);x.mu.Unlock()"},
		{"pointer field alias", "x:=new(state);p:=&x.n;x.mu.Lock();*p++;x.mu.Unlock()"},
		{"dynamic guard", "var a [2]state;i:=0;a[i].mu.Lock();a[1].n++;a[1].mu.Unlock()"},
		{"address through closure", "var a state;fn:=func(){s=a};a.mu.Lock();fn();a.mu.Unlock()"},
		{"whole copy", "s.mu.Lock();s.n++;s.mu.Unlock();t:=s;_=t"},
		{"overwrite", "s.mu.Lock();s=state{};s.mu.Unlock()"},
		{"wrong guard", "s.mu.Lock();s.n++;s.mu.Unlock();s.other.Lock();s.n++;s.other.Unlock()"},
		{"wrong unlock", "s.mu.Lock();s.n++;s.other.Unlock()"},
		{"exposed guard", "p:=&s.mu;p.Lock();s.n++;s.mu.Unlock()"},
		{"record address", "p:=&s;p.mu.Lock();s.n++;p.mu.Unlock()"},
		{"escaped prefix", "s.mu.Lock();s.n++;s.mu.Unlock();f:=func(){_=s};f()"},
		{"unguarded", "s.mu.Lock();s.n++;s.mu.Unlock();println(s.n)"},
		{"data address", "s.mu.Lock();p:=&s.n;s.mu.Unlock();*p++"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
type state struct{mu,other sync.Mutex;n int}
var s state
func main(){`+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected checked rejection for %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

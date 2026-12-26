// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestRWMutex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "counter/value.go", `package counter
import "sync"
var mu sync.RWMutex
var state struct{ a [2]int }
func Add(){
	mu.Lock()
	defer mu.Unlock()
	state.a[0]++
	state.a[1]+=2
}
func Get()int{
	mu.RLock()
	defer mu.RUnlock()
	return state.a[0]+state.a[1]
}
func Try()bool{
	if mu.TryLock(){
		state.a[0]+=2
		mu.Unlock()
		if mu.TryRLock(){
			n:=state.a[0]
			mu.RUnlock()
			return n==42
		}
	}
	return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/counter"
func update(out chan int){for range 40{counter.Add()};out<-1}
func main(){
	ch:=make(chan int)
	go update(ch)
	done:= <-ch
	if done==1 && counter.Get()==120 && counter.Try() && counter.Get()==122{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRWMutexReject(t *testing.T) {
	const prefix = `package main
import "sync"
var mu,other sync.RWMutex
var state struct{counts [2]int}
var count int
func main(){`
	for _, tc := range []struct{ name, body string }{
		{"write", "mu.RLock();count++;mu.RUnlock()"},
		{"field store", "mu.RLock();state.counts[0]=1;mu.RUnlock()"},
		{"field increment", "mu.RLock();state.counts[1]++;mu.RUnlock()"},
		{"try write", "if mu.TryRLock(){count++;mu.RUnlock()}"},
		{"read release", "mu.RLock();mu.Unlock()"},
		{"write release", "mu.Lock();mu.RUnlock()"},
		{"upgrade", "mu.RLock();mu.Lock();mu.Unlock();mu.RUnlock()"},
		{"recursive", "mu.RLock();mu.RLock();mu.RUnlock();mu.RUnlock()"},
		{"different locks", "mu.Lock();count++;mu.Unlock();other.RLock();n:=count;other.RUnlock();println(n)"},
		{"unlocked read", "mu.Lock();count++;mu.Unlock();println(count)"},
		{"unlocked write", "mu.RLock();n:=count;mu.RUnlock();count=n+1"},
		{"wrong defer", "mu.RLock();defer mu.Unlock()"},
		{"store in defer tail", "mu.RLock();defer mu.RUnlock();count++"},
		{"address", "mu.RLock();p:=&count;mu.RUnlock();*p++"},
		{"ignored try", "mu.TryRLock()"},
		{"exit", "mu.RLock();return"},
		{"suspension", "c:=make(chan int,1);mu.RLock();c<-count;mu.RUnlock()"},
		{"trap", "mu.RLock();n:=1/count;mu.RUnlock();println(n)"},
		{"copy", "m:=mu;m.RLock();m.RUnlock()"},
		{"alias", "p:=&mu;p.RLock();p.RUnlock()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prefix+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

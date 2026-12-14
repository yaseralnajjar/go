// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"strings"
	"testing"
)

func TestMutex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func local() int {
 var m sync.Mutex
 m.Lock()
 x:=5
 m.Unlock()
 if m.TryLock(){
  x++
  m.Unlock()
 }
 return x
}
func main(){if local()==6{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMutexPackage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "locked/locked.go", `package locked
import "sync"
var lock sync.Mutex
var count int
var sum float64
func Sum()float64{lock.Lock();defer lock.Unlock();return sum}
func Add(i int){
 lock.Lock()
 count+=i
 sum+=0.5
 lock.Unlock()
}
func Get()int{
 lock.Lock()
 n:=count
 lock.Unlock()
 return n
}
func TryAdd(i int)bool{
 if lock.TryLock(){
  count+=i
  lock.Unlock()
  return true
 }
 return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/locked"
func work(c chan int,n int){
 for range 128{locked.Add(n)}
 c<-n
}
func main(){
 c:=make(chan int)
 for i:=range 8{go work(c,i)}
 for range 8{<-c}
 if locked.Sum()==512&&locked.TryAdd(1)&&locked.Get()==128*28+1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMutexReject(t *testing.T) {
	const start = `package main
import "sync"
var mu,other sync.Mutex
var count int
func add(){count++}
func use(m *sync.Mutex){m.Lock();m.Unlock()}
`
	for _, tc := range []struct{ name, src string }{
		{"unpaired", "mu.Lock()"},
		{"unlock", "mu.Unlock()"},
		{"wrong mutex", "mu.Lock();other.Unlock()"},
		{"nested", "mu.Lock();other.Lock();other.Unlock();mu.Unlock()"},
		{"read outside", "mu.Lock();count++;mu.Unlock();_=count"},
		{"inconsistent", "mu.Lock();count++;mu.Unlock();other.Lock();count++;other.Unlock()"},
		{"write outside", "mu.Lock();count++;mu.Unlock();count++"},
		{"hidden writer", "mu.Lock();count++;mu.Unlock();add()"},
		{"call", "mu.Lock();add();mu.Unlock()"},
		{"copy", "mu.Lock();mu.Unlock();x:=mu;x.Lock();x.Unlock()"},
		{"alias", "p:=&mu;p.Lock();p.Unlock()"},
		{"pass", "use(&mu)"},
		{"local lock", "var m sync.Mutex;m.Lock();count++;m.Unlock()"},
		{"suspend", "c:=make(chan int,1);mu.Lock();c<-1;mu.Unlock()"},
		{"transfer", "mu.Lock();return"},
		{"panic", "mu.Lock();panic(1)"},
		{"defer before acquisition", "defer mu.Unlock();mu.Lock()"},
		{"deferred suspension", "c:=make(chan int,1);mu.Lock();defer mu.Unlock();c<-1"},
		{"deferred early return", "mu.Lock();defer mu.Unlock();if count==2{return};count++"},
		{"try", "if mu.TryLock(){count++}"},
		{"wrong try", "if mu.TryLock(){other.Unlock()}"},
		{"discard try", "mu.TryLock()"},
		{"conditional", "mu.Lock();if count==1{return};mu.Unlock()"},
		{"trap", "mu.Lock();count/=count;mu.Unlock()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			header := start
			if tc.name != "pass" {
				header = strings.ReplaceAll(header, "func use(m *sync.Mutex){m.Lock();m.Unlock()}", "")
			}
			if !strings.Contains(tc.src, "add()") {
				header = strings.ReplaceAll(header, "func add(){count++}", "")
			}
			write(t, dir, "main.go", header+"func main(){"+tc.src+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected rejection: %v %s", err, out)
			}
		})
	}
}

func TestMutexDefer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var mu sync.Mutex
var n int
func inc(){
 mu.Lock()
 defer mu.Unlock()
 n++
}
func next(x int) int {
 mu.Lock()
 defer mu.Unlock()
 n+=x
 return n*2
}
func local(x int)int{
 var m sync.Mutex
 m.Lock()
 defer m.Unlock()
 return x+1
}
func main(){
 inc()
 if next(4)==10&&next(3)==16&&local(2)==3{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMutexAlias(t *testing.T) {
	dir := setup(t)
	write(t, dir, "alias/alias.go", `package alias
import "sync"
type Mutex = sync.Mutex`)
	write(t, dir, "main.go", `package main
import "example.org/check/alias"
var m alias.Mutex
func main(){m.Lock()}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "missing mutex unlock") {
		t.Fatalf("lock via alias: %v %s", err, out)
	}
}

func TestMutexInvalidDeclaration(t *testing.T) {
	dir := setup(t)
	run, _ := archiveCommands(t, dir)
	for _, decl := range []string{
		"func lock(p *int32)",
		"func unlock(p *uint64)",
		"func lock(p *uint32) bool",
		"func unlock(p, q *uint32)",
		"func lock(p uint32)",
		"func unlock(p ...uint32)",
	} {
		write(t, dir, "invalid.go", "package sync\n//go:noescape\n"+decl+"\n")
		out, err := run(testenv.GoToolPath(t), "tool", "compile", "-ownership", "-std", "-complete", "-p", "sync", "-o", "invalid.a", "invalid.go")
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s: %v %s", decl, err, out)
		}
	}
}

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

func TestMutexTuple(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var mu sync.Mutex
var left,right int
func update(){
 mu.Lock()
 var initial int
 a,b:=left,right
 left,right=b+1,a+initial+2
 mu.Unlock()
}
func main(){
 update()
 update()
 mu.Lock()
 a,b:=left,right
 mu.Unlock()
 println(a,b)
}`)
	checkProfiles(t, dir, "3 3\n")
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
var rw sync.RWMutex
var count int
func add(){count++}
func use(m *sync.Mutex){m.Lock();m.Unlock()}
`
	for _, tc := range []struct{ name, src string }{
		{"unpaired", "mu.Lock()"},
		{"unlock", "mu.Unlock()"},
		{"wrong mutex", "mu.Lock();other.Unlock()"},
		{"crossed unlock", "mu.Lock();other.Lock();mu.Unlock();other.Unlock()"},
		{"recursive", "mu.Lock();mu.Lock();mu.Unlock();mu.Unlock()"},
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
		{"signed shift", "mu.Lock();count=1<<count;mu.Unlock()"},
		{"signed compound shift", "mu.Lock();count>>=count;mu.Unlock()"},
		{"unsigned shift with trap", "mu.Lock();count<<=uint(1/count);mu.Unlock()"},
		{"tuple trap", "var n int;mu.Lock();count,n=n,1/count;mu.Unlock()"},
		{"tuple read lock", "var n int;rw.RLock();n,count=count,n;rw.RUnlock()"},
		{"tuple receive", "c:=make(chan int,1);var n int;mu.Lock();n,count=count,<-c;mu.Unlock();println(n)"},
		{"tuple conflicting guard", "var n int;mu.Lock();n,count=count,n;mu.Unlock();other.Lock();count++;other.Unlock()"},
		{"condition trap", "mu.Lock();if count/count>0{count++};mu.Unlock()"},
		{"short circuit trap", "mu.Lock();if count!=0 && 1/count>0{count++};mu.Unlock()"},
		{"branch trap", "mu.Lock();if count>0{count++}else{count/=count};mu.Unlock()"},
		{"branch unlock", "mu.Lock();if count==0{mu.Unlock()};mu.Unlock()"},
		{"branch suspend", "c:=make(chan int,1);mu.Lock();if count!=0{c<-1};mu.Unlock()"},
		{"branch call", "mu.Lock();if count==0{add()};mu.Unlock()"},
		{"branch missing unlock", "mu.Lock();if count>0{other.Lock()};mu.Unlock()"},
		{"branch panic", "mu.Lock();defer mu.Unlock();if count==0{panic(1)}"},
		{"branch return", "mu.Lock();if count==0{count++}else{return};mu.Unlock()"},
		{"try failure", "if mu.TryLock(){count++;mu.Unlock()}else{count++}"},
		{"reader store", "rw.RLock();if count!=0{count++};rw.RUnlock()"},
		{"different condition lock", "mu.Lock();count++;mu.Unlock();other.Lock();if count>0{n:=1;n++};other.Unlock()"},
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
		"func rwlock(p *uint32)",
		"func rlock(p *uint32, try bool)",
		"func rwunlock(p *uint32) bool",
		"func runlock(p *int32)",
	} {
		write(t, dir, "invalid.go", "package sync\n//go:noescape\n"+decl+"\n")
		out, err := run(testenv.GoToolPath(t), "tool", "compile", "-ownership", "-std", "-complete", "-p", "sync", "-o", "invalid.a", "invalid.go")
		if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
			t.Errorf("%s: %v %s", decl, err, out)
		}
	}
}

// The lock covers the whole record. Test nested selectors, RMW operations,
// a deferred unlock after a read, and publication through a package API.
func TestMutexRecord(t *testing.T) {
	dir := setup(t)
	write(t, dir, "counter/value.go", `package counter
import "sync"
var mu sync.Mutex
type row struct{ n int; sum int }
var state struct{ left row; buckets [2]row; last int }
func Add(i int){
	mu.Lock()
	state.left.n++
	state.buckets[1].sum+=i
	state.last=state.buckets[1].sum+state.left.n
	mu.Unlock()
}
func Snapshot() int {
	mu.Lock()
	defer mu.Unlock()
	return state.last
}
func Try() bool {
	if mu.TryLock(){
		state.buckets[0].n++
		n:=state.buckets[0].n
		mu.Unlock()
		return n==1
	}
	return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/counter"
func update(c chan<- int,n int) {
	for range 1024{counter.Add(n)}
	c<-1
}
func main(){
	c:=make(chan int)
	for i:=range 16{go update(c,i)}
	for range 16{<-c}
	if counter.Snapshot()==136*1024 && counter.Try(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// offset is evaluated before any init function runs. It sees either
// the value from the declaration or the zero value of the record.
func TestMutexStartup(t *testing.T) {
	for _, tc := range []struct{ name, decl, want string }{
		{"literal", "var state = stats{count:40}", "170"},
		{"init", "var state stats;func init(){state.count=40}", "90"},
		{"pointer", "var state = &stats{count:40}", "170"},
		{"call", "var state = stats{count:seed()};func seed()int{return 40}", "170"},
		{"locked init", "var state stats;func init(){mu.Lock();state.count=40;mu.Unlock()}", "90"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
var mu sync.Mutex
type stats struct{count int}
`+tc.decl+`
var offset=state.count
func init(){state.count++;offset++}
func update(c chan<- int){
	mu.Lock()
	state.count++
	offset++
	v:=state.count+offset
	mu.Unlock()
	c<-v
}
func main(){
	c:=make(chan int)
	go update(c)
	go update(c)
	a:= <-c
	b:= <-c
	if a+b==`+tc.want+`{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestMutexRecordReject(t *testing.T) {
	const start = `package main
import "sync"
var mu,other sync.Mutex
type row struct{ n int; buckets [2]int }
var state row
`
	for _, tc := range []struct{ name, decl, body string }{
		{"init helper", "func setup(){state.n++};func init(){setup()}", "setup()"},
		{"after init", "func init(){state.n=1}", "state.n++"},
		{"init alias", "var ref=&state.n", "*ref++"},
		{"launch in init", "func worker(c chan int){c<-state.n};func init(){c:=make(chan int);go worker(c);state.n= <-c}", ""},
		{"read outside", "", "println(state.n)"},
		{"sibling", "", "state.buckets[0]++"},
		{"overlapping replacement", "", "other.Lock();state=row{};other.Unlock()"},
		{"replace", "", "state=row{}"},
		{"copy", "", "q:=state;println(q.n)"},
		{"method", "func(r row) load()int{return r.n}", "println(state.load())"},
		{"alias", "", "p:=&state.n;*p++"},
		{"slice", "", "b:=state.buckets[:];b[1]++"},
		{"hidden", "func read()int{return state.n}", "println(read())"},
		{"nested call", "func read()int{return 1}", "mu.Lock();state.n=read();mu.Unlock()"},
		{"literal call", "func key()int{return 1}", "mu.Lock();state=row{buckets:[2]int{1:key()}};mu.Unlock()"},
		{"literal fault", "", "mu.Lock();state=row{buckets:[2]int{1:1/state.n}};mu.Unlock()"},
		{"literal guard", "var key int", "other.Lock();key++;other.Unlock();mu.Lock();state=row{n:key};mu.Unlock()"},
		{"dynamic index", "", "mu.Lock();state.buckets[state.n]++;mu.Unlock()"},
		{"excess mask", "", "mu.Lock();state.buckets[state.n&2]++;mu.Unlock()"},
		{"signed remainder", "", "mu.Lock();state.buckets[state.n%2]++;mu.Unlock()"},
		{"zero divisor", "", "mu.Lock();state.buckets[(1/state.n)&1]++;mu.Unlock()"},
		{"called index", "func key()int{return 0}", "mu.Lock();state.buckets[key()&1]++;mu.Unlock()"},
		{"unguarded index", "var k int", "k++;mu.Lock();state.buckets[k&1]++;mu.Unlock()"},
		{"index lock", "var k int", "other.Lock();k++;other.Unlock();mu.Lock();state.buckets[k&1]++;mu.Unlock()"},
		{"nested index", "", "mu.Lock();state.buckets[state.buckets[state.n]&1]++;mu.Unlock()"},
		{"divide", "", "mu.Lock();state.n/=state.n;mu.Unlock()"},
		{"local lock", "", "var m sync.Mutex;m.Lock();state.n++;m.Unlock()"},
		{"exported", "var State row", "mu.Lock();State.n++;mu.Unlock()"},
		{"indirect", "var p *row", "mu.Lock();p.n++;mu.Unlock()"},
		{"channel", "", "c:=make(chan int,1);mu.Lock();c<-state.n;mu.Unlock()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.decl+"\nfunc main(){mu.Lock();state.n++;mu.Unlock();"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

// The winner is scheduling dependent. The counts and the final balance
// must agree for every order of the workers and for both lock modes.
func TestMutexConditional(t *testing.T) {
	dir := setup(t)
	write(t, dir, "quota/quota.go", `package quota
import "sync"
var mu sync.RWMutex
var state struct{ used int; full bool; calls [2]int }
func Take(n int) {
 mu.Lock()
 defer mu.Unlock()
 if !state.full && n > 0 {
  if state.used+n <= 64 {
   state.used+=n
   state.calls[0]++
   state.full=state.used==64
  } else {state.calls[1]++}
 } else {state.calls[1]++}
}
func Count() int {
 mu.RLock()
 defer mu.RUnlock()
 n:=0
 if state.full {
  if state.calls[0]==state.used {n=state.calls[1]}
 } else if state.used>0 {n=state.used}
 return n
}
func Reset() bool {
 if mu.TryLock() {
  ok:=false
  if state.full && state.used==64 {
   state.used=0
   state.full=false
   ok=true
  }
  mu.Unlock()
  return ok
 }
 return false
}
func Empty() bool {
 if mu.TryRLock() {
  empty:=false
  if !state.full {empty=state.used==0}
  mu.RUnlock()
  return empty
 }
 return false
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/quota"
func worker(done chan int) {
 for range 32 {quota.Take(1)}
 done<-1
}
func main(){
 done:=make(chan int)
 for range 8 {go worker(done)}
 for range 8 {<-done}
 if quota.Count()==192 && quota.Reset() && quota.Empty(){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestMutexOrderPackage(t *testing.T) {
	d := setup(t)
	write(t, d, "stats/stats.go", `package stats
import "sync"
var first,last sync.Mutex
var middle sync.RWMutex
var x,y,z int

func Update(delta int) {
 first.Lock()
 defer first.Unlock()
 x+=delta
 if x>0 {
  middle.Lock()
  y+=delta
  last.Lock()
  z+=delta
  last.Unlock()
  middle.Unlock()
 }
}
func Read() int {
 first.Lock()
 defer first.Unlock()
 a:=x
 middle.RLock()
 defer middle.RUnlock()
 b:=y
 last.Lock()
 defer last.Unlock()
 return a+b+z
}
func Try() {
 if first.TryLock() {
  last.Lock()
  z++
  last.Unlock()
  first.Unlock()
 }
}
`)
	write(t, d, "main.go", `package main
import "example.org/check/stats"
func main(){
 stats.Update(12)
 stats.Update(1)
 stats.Try()
 println(stats.Read())
}`)
	checkProfiles(t, d, "40\n")
}

func TestMutexHelper(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var outer, middle, inner sync.Mutex
var total int
func add(delta int) int {
	inner.Lock()
	total+=delta
	result:=total
	inner.Unlock()
	return result
}
func update(delta int) int {
	middle.Lock()
	result:=add(delta)
	middle.Unlock()
	return result
}
func main() {
	outer.Lock()
	x:=update(2)
	y:=update(update(3))
	outer.Unlock()
	println(x,y)
}`)
	checkProfiles(t, dir, "2 10\n")
}

func TestMutexOrderReject(t *testing.T) {
	const head = `package main
import "sync"
var a,b,c sync.Mutex
var r sync.RWMutex
var x int
`
	for _, tc := range []struct{ name, helper, body string }{
		{"helper cycle", "func f(){a.Lock();a.Unlock()}", "a.Lock();f();a.Unlock()"},
		{"helper chain cycle", "func g(){c.Lock();c.Unlock()};func f(){b.Lock();g();b.Unlock()}", "a.Lock();f();a.Unlock();c.Lock();a.Lock();a.Unlock();c.Unlock()"},
		{"helper argument", "func f(v int){b.Lock();x=v;b.Unlock()}", "v:=0;a.Lock();f(1/v);a.Unlock()"},
		{"helper trap", "func f(){b.Lock();x/=x;b.Unlock()}", "a.Lock();f();a.Unlock()"},
		{"helper release gap", "func f(){b.Lock();b.Unlock();println(1)}", "a.Lock();f();a.Unlock()"},
		{"helper budget", "func f(){b.Lock();for range 2048{x++};b.Unlock()}", "a.Lock();for range 2048{f()};a.Unlock()"},
		{"opposite functions", "func f(){a.Lock();b.Lock();b.Unlock();a.Unlock()}", "f();b.Lock();a.Lock();a.Unlock();b.Unlock()"},
		{"indirect cycle", "func f(){c.Lock();a.Lock();a.Unlock();c.Unlock()}", "f();a.Lock();b.Lock();b.Unlock();a.Unlock();b.Lock();c.Lock();c.Unlock();b.Unlock()"},
		{"conditional cycle", "", "a.Lock();if x>0{b.Lock();b.Unlock()};a.Unlock();b.Lock();a.Lock();a.Unlock();b.Unlock()"},
		{"reader cycle", "", "r.RLock();a.Lock();a.Unlock();r.RUnlock();a.Lock();r.Lock();r.Unlock();a.Unlock()"},
		{"try cycle", "", "if a.TryLock(){b.Lock();b.Unlock();a.Unlock()};b.Lock();a.Lock();a.Unlock();b.Unlock()"},
		{"outer guard", "", "a.Lock();x++;b.Lock();x++;b.Unlock();a.Unlock()"},
		{"read only", "", "a.Lock();r.RLock();x++;r.RUnlock();a.Unlock()"},
		{"wrong mode", "", "a.Lock();r.RLock();r.Unlock();a.Unlock()"},
		{"nested local", "", "var m sync.Mutex;a.Lock();m.Lock();m.Unlock();a.Unlock()"},
		{"unpaired", "", "a.Lock();b.Lock();b.Unlock()"},
		{"suspend", "", "ch:=make(chan int,1);a.Lock();b.Lock();ch<-1;b.Unlock();a.Unlock()"},
		{"trap", "", "a.Lock();b.Lock();x/=x;b.Unlock();a.Unlock()"},
		{"return", "", "a.Lock();b.Lock();if x==0{return};b.Unlock();a.Unlock()"},
		{"release gap", "", "a.Lock();defer a.Unlock();a.Unlock();if true{return};a.Lock()"},
		{"inner release gap", "", "a.Lock();defer a.Unlock();b.Lock();defer b.Unlock();b.Unlock();b.Lock()"},
		{"crossed defer", "", "a.Lock();b.Lock();defer b.Unlock();a.Unlock()"},
		{"mismatched defer", "", "a.Lock();defer a.Unlock();r.RLock();defer r.Unlock()"},
		{"return before defer", "", "a.Lock();defer a.Unlock();if x==0{return};b.Lock();defer b.Unlock()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", head+tc.helper+"\nfunc main(){"+tc.body+"}")
			if strings.Contains(tc.name, "cycle") || tc.name == "opposite functions" {
				rejectProfilesWith(t, d, "acyclic acquisition order")
			} else {
				rejectProfiles(t, d)
			}
		})
	}
}

func TestMutexSnapshotReject(t *testing.T) {
	const src = `package main
import "sync"
type sample struct { A, B int }
type state struct { Values [2]sample; Seq int }
var current state
var mu, other sync.RWMutex
func publish(v state) { mu.Lock(); current=v; mu.Unlock() }
`
	for _, tc := range []struct{ name, code string }{
		{"unlocked return", "func load() state {return current}"},
		{"different guard", "func load() state {other.RLock();defer other.RUnlock();return current}"},
		{"shared destination", "func change(v state){mu.RLock();current=v;mu.RUnlock()}"},
		{"projected destination", "func change(){mu.RLock();current.Values[1]=current.Values[0];mu.RUnlock()}"},
		{"faulting index", "func load(i int)sample{mu.RLock();defer mu.RUnlock();return current.Values[i]}"},
		{"mixed result", "func load()(state,*sample){mu.RLock();defer mu.RUnlock();return current,&current.Values[0]}"},
		{"indirect read", "func load(p *sample){mu.Lock();current.Values[0]=*p;mu.Unlock()}"},
		{"indirect store", "func load(p *state){mu.RLock();*p=current;mu.RUnlock()}"},
		{"pointer field", "type ref struct{p *int};var saved ref;func save(v ref){mu.Lock();saved=v;mu.Unlock()}"},
		{"nested lock", "type inner struct{ m sync.Mutex };var s inner;func save(v inner){mu.Lock();s=v;mu.Unlock()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+tc.code+"\nfunc main(){var s state;publish(s)}")
			rejectProfiles(t, dir)
		})
	}
}

// Check both sides of publication. Every subscript in a critical
// section must be valid before a worker can run without yielding.
func TestGuardedRanges(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"snapshot", `
 var counters [4]int
 var sum int
 for round:=range 3{
  wg.Go(func(){mu.Lock();for i:=range 4{counters[i]+=i+1};mu.Unlock()})
  mu.Lock()
  sum=0
  for i:=range 4{sum+=counters[i]}
  mu.Unlock()
  wg.Wait()
  if sum!=round*10 && sum!=(round+1)*10{return}
 }
 println(counters[0],counters[3])`, "3 12\n"},
		{"nested", `
 var counts [2][3]int
 for range 3{
  wg.Go(func(){
   mu.Lock()
   for i:=range 2{
    for j:=range 3{counts[i][j]+=i+j}
   }
   mu.Unlock()
  })
 }
 wg.Wait()
 println(counts[0][2],counts[1][2])`, "6 9\n"},
		{"header", `
 s:=make([]int,0,8)
 for round:=range 4{
  base:=round&3
  v:=s[base:base+4:base+5]
  wg.Go(func(){
   mu.Lock()
   for i:=range 4 { v[i]++ }
   mu.Unlock()
  })
  wg.Wait()
 }
 println(s[:7][3],s[:7][6])`, "4 1\n"},
		{"variable", `
 var data [4]int
 for k:=range 4 {
  wg.Go(func(){
   mu.Lock()
   for i:=range (k&3){data[i]++}
   mu.Unlock()
  })
 }
 wg.Wait()
 println(data[0],data[1],data[2],data[3])`, "3 2 1 0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sync"
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
`+tc.body+"}")
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestGuardedRangeReject(t *testing.T) {
	const start = `package main
import "sync"
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 var counts [4]int
 for round:=range 2{
  wg.Go(func(){mu.Lock();counts[0]++;mu.Unlock()})
 `
	const end = `
  wg.Wait()
  counts[0]+=round
 }
 println(counts[0])
}`
	for _, tc := range []struct{ name, body, want string }{
		{"unguarded", "round+=counts[0]", "requires the protecting mutex"},
		{"unlocked loop", "for i:=range 4{round+=counts[i]}", "requires the protecting mutex"},
		{"bypass", "if round==1{continue}", "reach the matching join"},
		{"short", "mu.Lock();for i:=range 5{counts[i]++};mu.Unlock()", "ownership:"},
		{"unbounded", "mu.Lock();for range counts[0]{round++};mu.Unlock()", "scheduler budget"},
		{"product", "mu.Lock();for range 2048{for range 1024{counts[0]++}};mu.Unlock()", "scheduler budget"},
		{"mutated", "mu.Lock();for i:=range 4{i++;counts[i]++};mu.Unlock()", "ownership:"},
		{"outer", "mu.Lock();for i:=range 4{for range 2{i++;counts[i]++}};mu.Unlock()", "ownership:"},
		{"release", "mu.Lock();for range 4{mu.Unlock()};mu.Unlock()", "ownership:"},
		{"return", "mu.Lock();for i:=range 4{if i==round{return}};mu.Unlock()", "ownership:"},
		{"fault", "mu.Lock();for i:=range 4{counts[i]+=4/i};mu.Unlock()", "ownership:"},
		{"launch", "mu.Lock();for range 4{wg.Go(func(){})};mu.Unlock()", "ownership:"},
		{"wrong lock", "var other sync.Mutex;other.Lock();for i:=range 4{counts[i]++};other.Unlock()", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", start+tc.body+end)
			rejectProfilesWith(t, dir, tc.want)
		})
	}
}

// Losing the phase plan must not turn every launch and channel use
// into a separate error. Diagnose the conflicting read at its source.
func TestGuardedParentDiagnostic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
func main(){
 var mu sync.Mutex
 var wg sync.WaitGroup
 var count int
 done:=make(chan *int,2)
 for range 2 {
  wg.Go(func(){mu.Lock();count++;mu.Unlock();done<-new(int)})
  observed:=count
  wg.Wait()
  println(observed)
 }
 close(done)
 for n:=range done {println(*n)}
}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		out, err := build(t, dir, flags...)
		if err == nil || strings.Count(out, "ownership:") != 1 || !strings.Contains(out, "requires the protecting mutex") {
			t.Fatalf("want one guard diagnostic for %v, got %v %s", flags, err, out)
		}
	}
}

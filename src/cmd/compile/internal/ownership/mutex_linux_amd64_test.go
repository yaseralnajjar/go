// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutexWorkers(t *testing.T) {
	checkMutexThreads(t, "mutex", func(src []byte) []byte {
		// Thin out lock traffic for tracing, keeping the same parallel launch
		// threshold and final result. Exercise serial dispatch as well when
		// Linux refuses to create the auxiliary threads.
		probe := bytes.Replace(src, []byte("for range iterations {"), []byte("for i:=range iterations {if i&255!=0{continue}"), 1)
		probe = bytes.Replace(probe, []byte("total += step"), []byte("total += step*256"), 1)
		return probe
	})
}

func TestRWMutexWorkers(t *testing.T) {
	checkMutexThreads(t, "rwmutex", func(src []byte) []byte {
		return bytes.Replace(src, []byte("const stride = 16"), []byte("const stride = 1024"), 1)
	})
}

// Readers hold the shared lock while contending for the inner mutex.
func TestMutexOrderWorkers(t *testing.T) {
	const source = `package main
import "sync"
const iterations = 1<<20
var outer sync.RWMutex
var inner sync.Mutex
var total int
func work(done chan int,step int){
 for i:=range iterations {
  if i&63!=0 {continue}
  outer.RLock()
  inner.Lock()
  total+=step
  inner.Unlock()
  outer.RUnlock()
 }
 done<-step
}
func main(){
 done:=make(chan int)
 for i:=range 4 {go work(done,i+1)}
 for range 4 {<-done}
 inner.Lock()
 n:=total
 inner.Unlock()
 if n==10*(iterations/64){println("ok")}
}`
	checkMutexProgram(t, 4, []byte(source), func(src []byte) []byte {
		probe := bytes.Replace(src, []byte("i&63"), []byte("i&1023"), 1)
		return bytes.Replace(probe, []byte("iterations/64"), []byte("iterations/1024"), 1)
	})
}

func checkMutexThreads(t *testing.T, name string, thin func([]byte) []byte) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	checkMutexProgram(t, 4, src, thin)
}

func checkMutexProgram(t *testing.T, threads int, src []byte, thin func([]byte) []byte) {
	t.Helper()
	requireWorkerTrace(t)
	t.Setenv("GOMAXPROCS", fmt.Sprint(threads))
	dir := setup(t)
	write(t, dir, "main.go", string(src))
	app := filepath.Join(dir, "app")
	checkProfiles(t, dir, "ok\n")
	probe := thin(src)
	if bytes.Equal(probe, src) {
		t.Fatal("could not reduce lock traffic")
	}
	write(t, dir, "main.go", string(probe))
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, inject := range []string{"", "clone:error=EAGAIN"} {
		trace := filepath.Join(t.TempDir(), "events")
		args := []string{"-f", "-qq", "-e", "trace=clone,futex", "-o", trace}
		if inject != "" {
			args = append(args, "-e", "inject="+inject)
		}
		if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%q: %v %s", inject, err, out)
		}
		b, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		clones := bytes.Count(b, []byte("clone("))
		if inject == "" && clones != threads-1 || inject != "" && (clones == 0 || !bytes.Contains(b, []byte("EAGAIN"))) {
			t.Fatalf("%q: got %d clone calls", inject, clones)
		}
		t.Logf("clones=%d waits=%d wakes=%d", clones, bytes.Count(b, []byte("FUTEX_WAIT_PRIVATE")), bytes.Count(b, []byte("FUTEX_WAKE_PRIVATE")))
	}
}

// Hold the successful fast path in a traced write. The other workers
// must sleep in the kernel. The installed runtime has no test hooks.
func TestMutexWakeChain(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var mu sync.Mutex
var counter int
var stats struct{ sum [2]int }
func work(c chan int){
 n:=0
 for i:=range 1<<20{n+=i}
 mu.Lock()
 counter++
 stats.sum[1]+=counter*counter
 x:=counter+stats.sum[1]
 mu.Unlock()
 if n>0{c<-x}
}
func main(){
 c:=make(chan int)
 for range 4{go work(c)}
 total:=0
 for range 4{x:=<-c;total+=x}
 // Each worker reports the next count plus the running sum of squares.
 if total==2+7+17+34{println("ok")}
}`)
	const name = "ownership_mutex_linux_amd64.go"
	orig := filepath.Join(testenv.GOROOT(t), "src", "runtime", name)
	b, err := os.ReadFile(orig)
	if err != nil {
		t.Fatal(err)
	}
	const locked = "if atomic.Cas(state, 0, 1) {"
	if bytes.Count(b, []byte(locked)) != 1 {
		t.Fatal("expected a unique fast path")
	}
	overlay := t.TempDir()
	write(t, overlay, name, string(bytes.Replace(b, []byte(locked), []byte(locked+`ownershipWrite("held\n")`), 1)))
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{orig: filepath.Join(overlay, name)}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "overlay.json", string(data))
	if out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(dir, "overlay.json")); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	// The program lock takes its fast path once, then the final
	// println takes the uncontended output lock.
	checkMutexWakeChain(t, dir, "main.mu", "held\nheld\nok\n")
}

// Delay each write in the unmodified executable. The first writer
// holds the output lock while all three other workers enter the kernel.
func TestOutputWakeChain(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	write(t, dir, "main.go", parallelProgram+`
func work(c chan int){
 n:=0
 for i:=range iterations{n+=i}
 if n==totalWork{println("ok")}
 c<-n
}
func main(){
 c:=make(chan int)
 for range 4{go work(c)}
 for range 4{<-c}
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	checkMutexWakeChain(t, dir, "runtime.ownershipOutput", strings.Repeat("ok\n", 4))
}

func checkMutexWakeChain(t *testing.T, dir, symbol, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trace")
	app := filepath.Join(dir, "app")
	out, err := testenv.Command(t, "strace", "-ff", "-qq", "-e", "trace=clone,write,futex", "-e", "inject=write:delay_exit=150ms", "-o", path, app).CombinedOutput()
	if err != nil || string(out) != want {
		t.Fatalf("trace: %v %q", err, out)
	}
	files, err := filepath.Glob(path + ".*")
	if err != nil {
		t.Fatal(err)
	}
	// The scheduler also waits on private futexes when reusing a helper.
	// Count only transfers on the lock under test.
	f, err := elf.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	var lock string
	for _, sym := range syms {
		if sym.Name == symbol {
			lock = fmt.Sprintf("futex(%#x,", sym.Value)
		}
	}
	if lock == "" {
		t.Fatalf("missing mutex symbol %s", symbol)
	}
	waits, wakes := 0, 0
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(line, lock) {
				continue
			}
			if strings.Contains(line, "FUTEX_WAIT_PRIVATE") && strings.HasSuffix(line, "= 0") {
				waits++
			}
			if strings.Contains(line, "FUTEX_WAKE_PRIVATE") && strings.HasSuffix(line, "= 1") {
				wakes++
			}
		}
	}
	if waits != 3 || wakes != 3 {
		t.Fatalf("observed %d waits and %d wakes, want three of each", waits, wakes)
	}
}

func TestRWMutexPrivateCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
var mu sync.RWMutex
var v int
func main(){mu.Lock();v++;mu.Unlock();mu.RLock();n:=v;mu.RUnlock();println(n)}`)
	const file = "ownership_rwmutex_linux_amd64.go"
	const marker = "func ownershipRWMutexUnlock(state *uint32) {"
	for _, tc := range []struct{ name, call, want string }{
		{"wait", "ownershipRWMutexWait(state,0)", "invalid reader-writer lock transition"},
		{"runtime", "ownershipRWMutexRUnlock(state)", "invalid mutex call"},
		{"futex", "futex(nil,0,0,nil,nil,0)", "invalid futex call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overlay := runtimeSourceOverlay(t, file, [2]string{marker, marker + "\n " + tc.call})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("unexpected link result: %v %s", err, out)
			}
		})
	}
}

// The local lock and its protected storage must retain their identity
// across real parallel launches and when Linux denies every clone.
func TestParallelSharedCaptures(t *testing.T) {
	const source = `package main
import "sync"
func main() {
	var mu sync.Mutex
	var total int
	done:=make(chan int)
	for i:=range 12 {
		go func() {
			for k:=range 1<<20 {
				if k&63!=0 {continue}
				mu.Lock()
				total+=i+1
				mu.Unlock()
			}
			done<-i
		}()
	}
	for range 12 {<-done}
	if total==78*(1<<20)/64 {println("ok")}
}`
	checkMutexProgram(t, 12, []byte(source), func(src []byte) []byte {
		probe := bytes.Replace(src, []byte("k&63"), []byte("k&1023"), 1)
		return bytes.Replace(probe, []byte("/64"), []byte("/1024"), 1)
	})
}

func TestMutexSnapshots(t *testing.T) {
	t.Setenv("GOMAXPROCS", "12")
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "leaf/store.go"} {
		data, err := os.ReadFile(filepath.Join("testdata/bench/guardcopy", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	checkProfiles(t, dir, "ok\n")
	// The error branch sends and returns. Its channel operation
	// must not serialize the iterations that reach the backedge.
	checkParallelSnapshots(t, dir)
}

func TestSharedOwnerThreads(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sync"
type Row struct{a,b int}
type Box struct{rows [2]Row; count int}
func main(){
	var mu sync.Mutex
	var wg sync.WaitGroup
	p:=new(Box)
	q:=&p.rows[1]
	r:=&q.a
	s:=r
	*s=1
	for i:=range 12 {
		wg.Go(func(){
			for j:=range 1<<20 {
				if j&255!=0 {continue}
				mu.Lock()
				*s+=i+1
				p.count++
				p.rows[i&1].b++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	const n=1<<20/256
	if p.rows[1].a==1+78*n && q.b==6*n && p.rows[0].b==6*n && p.count==12*n {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	checkParallelSnapshots(t, dir)
}

func checkParallelSnapshots(t *testing.T, dir string) {
	t.Helper()
	t.Run("parallel", func(t *testing.T) {
		requireWorkerTrace(t)
		t.Setenv("GOMAXPROCS", "12")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("build %v: %v %s", flags, err, out)
			}
			trace := filepath.Join(t.TempDir(), "events")
			app := filepath.Join(dir, "app")
			if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=clone", "-o", trace, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("run %v: %v %q", flags, err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(data, []byte("clone(")) != 11 || bytes.Contains(data, []byte("= -1")) {
				t.Fatalf("%v: want eleven helpers, got %s", flags, data)
			}
		}
	})
}

func TestVersionThreads(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "store/store.go"} {
		data, err := os.ReadFile(filepath.Join("testdata/bench/versions", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	checkProfiles(t, dir, "ok\n")
	checkParallelSnapshots(t, dir)
}

func TestAtomicPublicationThreads(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "data/data.go"} {
		data, err := os.ReadFile(filepath.Join("testdata/bench/publication", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	checkProfiles(t, dir, "ok\n")
	checkParallelSnapshots(t, dir)
}

// A protected variable and an atomic cell alias the same immutable
// generation. Observe it under both protocols, including after the join.
func TestMixedPublicationThreads(t *testing.T) {
	const src = `package main

import (
	"sync"
	"sync/atomic"
)

type version struct {
	sequence int
	inverse int
}

func main() {
	const writers = 12
	const updates = 2048
	var mu sync.Mutex
	var group sync.WaitGroup
	var latest atomic.Pointer[version]
	head := &version{0, -1}
	first := head
	latest.Store(head)
	for range writers {
		group.Go(func() {
			sum := 0
			for i := range updates * 512 {
				sum += i & 511
				if i&511 != 511 {
					continue
				}
				mu.Lock()
				old := head
				head = &version{old.sequence + 1, old.inverse - 1}
				ok := latest.CompareAndSwap(old, head)
				distinct := old != head
				mu.Unlock()
				view := latest.Load()
				if sum != 511*256 || !ok || !distinct || view == old || view.sequence <= old.sequence || view.inverse != ^view.sequence {
					println("torn publication")
				}
				sum = 0
			}
		})
	}
	group.Wait()
	final := latest.Load()
	if final == head && first != final && first.sequence == 0 && final.sequence == writers*updates {
		println("ok")
	}
}`
	for _, kind := range []string{"Pointer", "Value"} {
		t.Run(kind, func(t *testing.T) {
			dir := setup(t)
			code := src
			if kind == "Value" {
				code = strings.ReplaceAll(code, "atomic.Pointer[version]", "atomic.Value")
				code = strings.ReplaceAll(code, "latest.Load()", "latest.Load().(*version)")
			}
			write(t, dir, "main.go", code)
			checkProfiles(t, dir, "ok\n")
			checkParallelSnapshots(t, dir)
		})
	}
}

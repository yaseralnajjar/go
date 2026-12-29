// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerFanIn(t *testing.T) {
	for _, capacity := range []int{0, 1, 3, 256, 257, 1025} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/send.go", `package leaf
func Send(c chan<- int, i, n int) {
	if cap(c) == n && len(c) <= n { c <- i } else { c <- -1 }
}`)
			write(t, dir, "main.go", fmt.Sprintf(`package main
import "example.org/check/leaf"
func main() {
	const n = %d
	c := make(chan int, n)
	for i := range 64 { go leaf.Send(c, i, n) }
	var seen uint64
	for range 64 {
		v := <-c
		seen |= uint64(1) << uint(v)
	}
	if seen == ^uint64(0) && len(c) == 0 && cap(c) == n { println("pass") }
}`, capacity))
			compareOutputs(t, dir, "pass\n")
		})
	}
}

func TestWorkerLaunchOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(p *int) int { *p++; return *p }
func pair(c chan int, x, y int) { c <- 10*x+y }
func add(c chan<- int, x int) { c <- x }
func main() {
	c := make(chan int, 1)
	n := 0
	go pair(c, next(&n), next(&n))
	x := <-c
	for range 2 { go pair(c, next(&n), next(&n)) }
	for i := range uint8(3) { go add(c, int(i)+n) }
	go add(c, next(&n))
	for range 6 { x += <-c }
	if x == 12+34+56+6+7+8+7 && n == 7 { println("pass") }
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestWorkerBufferOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- int, n int) { for i := range 1000 { c <- n+i } }
func main() {
	c := make(chan int, 3)
	go send(c, 0)
	go send(c, 1000)
	go send(c, 2000)
	a, b, d := 0, 1000, 2000
	for range 3000 {
		v := <-c
		if v < 1000 { if v != a { return }; a++ } else if v < 2000 {
			if v != b { return }; b++
		} else { if v != d { return }; d++ }
	}
	if a == 1000 && b == 2000 && d == 3000 { println("pass") }
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestWorkerRangeReject(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"for i := range 1<<31-1 { go send(c,i) }", "too many direct worker spawns"},
		{"go send(c,0); for i := range 1<<31-2 { go send(c,i) }", "too many direct worker spawns"},
		{"n:=2; n++; for i := range n { go send(c,i) }", "bounded integer"},
		{"var i int; for i = range 2 { go send(c,i) }", "fresh index"},
		{"for range 0 { go send(c,0) }", "bounded integer"},
		{"for i := range 1 { go send(make(chan int), i) }", "worker requires the channel made by main"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc send(c chan int, v int){ c<-v }\nfunc main(){c:=make(chan int,1);_=c;"+tc.body+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestWorkerBufferedCleanup(t *testing.T) {
	const prelude = `package main
type Page [12289]byte
func page(n byte) *Page { p:=new(Page); p[12288]=n; return p }
func sender(c chan<- *Page, v byte) {
	p:=page(v); c<-p
	q:=page(v+1); c<-q
	r:=page(v+2); c<-r
	println("late")
}
func receiver(c <-chan *Page) { p:=<-c; _=p[0]; println("late") }
`
	for _, tc := range []struct{ name, body, events string }{
		// When main resumes the first send has completed, the buffer
		// owns the second page and three senders are waiting. Receiving
		// the second page transfers the third page into the buffer.
		{"matched and blocked senders", `
	c:=make(chan *Page,1)
	go sender(c,1); go sender(c,4); go sender(c,7)
	a:=<-c; b:=<-c
	if a[12288]==1 && b[12288]==2 { println("pass") }`,
			"A B 1 2 3 stack3 4 stack4 5 write -2 -1 -B -4 -stack3 -5 -stack4 -3 -A"},
		{"undispatched receivers", `
	c:=make(chan *Page,2)
	for range 3 { go receiver(c) }
	p:=page(1); c<-p
	q:=page(2); c<-q
	if len(c)==2 { println("pass") }`, "A 1 2 write -1 -2 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", prelude+"func main(){"+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

// The worker recovers after moving one page to main. Its deferred borrower
// must observe the other page before the drop, even on a loop exit.
func TestWorkerRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Page [12289]byte
func page(n byte)*Page{p:=new(Page);p[0]=n;return p}
func note(p *Page){if p[0]==1 {println("pass")}}
func w(c chan<- *Page) {
	p:=page(1)
	defer note(p)
	defer func(){ if recover()!=nil { _=1 } }()
	q:=page(2); c<-q
	for i:=range 3 {
		r:=page(byte(i))
		if r[0]==1 {panic(i)}
	}
}
func main(){c:=make(chan *Page);go w(c);v:=<-c;_=v[0]}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A B 1 2 3 -3 4 write -4 -1 -B -2 -A")
	}
}

// A deadlock is fatal. Before reporting it, the runtime must drain all
// waiting frames and buffered owners without running user defers or
// allowing the next statement in a suspended call to execute.
func TestWorkerDeadlockCleanup(t *testing.T) {
	const want = "fatal error: all goroutines are asleep - deadlock!\n"
	for _, tc := range []struct{ name, code string }{
		{"single helper", `
// Exceed the pooled page size so each owner has an observable lifetime.
type payload [2049]int
func w(c chan int,d chan *payload){p:=new(payload);v:=<-c;p[0]=v;d<-p;println("late")}
func start() int {
 c:=make(chan int)
 d:=make(chan *payload)
 for range 64 {go w(c,d)}
 return <-c
}
func main(){if start()==0{println("late")}}
`},
		{"full queue", `
func w(c chan *Page){ defer println("defer"); p:=page(); c<-p; println("late") }
func main(){
	c:=make(chan *Page,1)
	for range 64 {go w(c)}
	p:=page(); c<-p
	q:=page(); c<-q
	println("late")
}`},
		{"blocked selects", `
func w(a,b chan int){
    p:=page()
    select{case <-a:p[0]=1;case <-b:p[0]=2}
    println("late")
}
func main(){
    a:=make(chan int)
    b:=make(chan int)
    for range 64 {go w(a,b)}
    p:=page()
    select{case <-a:p[0]=1;case <-b:p[0]=2}
    println("late")
}`},
		{"empty queue", `
func w(c chan *Page){ p:=page(); q:=<-c; q[0]=p[0]; println("late") }
func main(){
	c:=make(chan *Page)
	for range 64 {go w(c)}
	p:=page(); q:=<-c
	q[0]=p[0]
	println("late")
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type Page [512]int
//go:noinline
func page()*Page{return new(Page)}
`+tc.code)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				traceWorkerSnapshots(t, app, 0, 0, 2, want, nil, nil)
				testenv.MustHaveExecPath(t, "strace")
				trace := filepath.Join(dir, "trace")
				out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", trace, app).CombinedOutput()
				if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || string(out) != want {
					t.Fatalf("trace %v: %v %q", flags, err, out)
				}
				var sizes []int
				if tc.name == "single helper" {
					for range 64 {
						sizes = append(sizes, 2049*8)
					}
				}
				events := workerMappingEvents(t, trace, sizes...)
				if len(sizes) != 0 && len(events) != 2*(65+len(sizes)) {
					t.Fatalf("want 65 stacks and 64 payloads: %v", events)
				}
				if len(events) < 2*66 || events[len(events)-1] != "-A" {
					t.Fatalf("expected 65 retired stacks and overflow storage: %v", events)
				}
			}
		})
	}
}

func TestWorkerIndexSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func bump(i *int) int { *i+=100; return *i }
func w(c chan int, n int) { c<-n }
func main() {
	c:=make(chan int,2)
	for i:=range 5 { go w(c, bump(&i)) }
	for i:=range 5 { go w(c, func() int { i+=100; return i }()) }
	sum:=0
	for range 10 { sum+=<-c }
	if sum==1020 { println("pass") }
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestWorkerLaunchPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(c chan int, v int) { c<-v }
func main() {
	c:=make(chan int)
	go w(c,7)
	n:=<-c
	if n==7 { println("pass") }
	return
	go w(c,9)
}`)
	compareOutputs(t, dir, "pass\n")
}

// Receiving the first owner is not a join. Each worker keeps a second
// owner in a pending send while main advances or breaks out of the loop.
func TestWorkerRangeTailCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Page [12289]byte
func send(c,d chan *Page,i int){
	p:=new(Page);p[0]=byte(i);c<-p
	q:=new(Page);q[0]=byte(i+1);d<-q
	println("late")
}
func main(){
	c:=make(chan *Page)
	d:=make(chan *Page)
	sum:=0
	for i:=range 5{
		go send(c,d,i)
		p:=<-c
		sum+=int(p[0])
		if i==0{continue}
		break
	}
	if sum==1{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	checkUnwindTrace(t, dir, "A B 1 2 -1 stack3 3 4 -3 write -2 -B -4 -stack3 -A")
}

// A completed worker can leave its cleared stack in the loop cache.
// A return bypasses the ordinary loop epilogue and drains it on g0.
func TestWorkerRangeStack(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"full", `for i:=range 1024{go send(c,i);sum+=<-c};if sum==523776{println("pass")}`, "A B -B write -A"},
		{"break", `for i:=range 1024{go send(c,i);sum+=<-c;if i==3{break}};if sum==6{println("pass")}`, "A B -B write -A"},
		{"return", `for i:=range 1024{go send(c,i);sum+=<-c;if i==3&&sum==6{println("pass");return}}`, "A B write -B -A"},
		{"continue", `for i:=range 7{go send(c,i);sum+=<-c;if i!=6{continue};if sum==21{println("pass")}}`, "A B write -B -A"},
		{"successive", `for i:=range 4{go send(c,i);sum+=<-c};for i:=range 9{go send(c,i);sum+=<-c};if sum==42{println("pass")}`, "A B -B stack3 -stack3 write -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func send(c chan int,i int){c<-i}
func main(){c:=make(chan int);sum:=0;`+tc.body+"}")
			checkUnwindTrace(t, dir, tc.want)
		})
	}
}

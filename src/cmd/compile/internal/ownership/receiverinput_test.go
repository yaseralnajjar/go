// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestReceiverInputs(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"service", `
import "sync"
type server struct {
	mu sync.Mutex
	sum, factor int
	done chan int
}
func(s *server) work(i int) {
	s.mu.Lock()
	s.sum += i*s.factor
	s.mu.Unlock()
	s.done <- i
}
func(s *server) serve(n int) {
	work := s.work
	for i:=range n { go work(i) }
}
func(s *server) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sum
}
func main(){
	done := make(chan int)
	s := &server{factor:3, done:done}
	go s.serve(128)
	for range 128 { <-done }
	println(s.total())
}`, "24384"},
		{"broadcast", `
import "time"
type event struct { changed chan struct{}; result chan int }
func(e *event) wait() {
	select {
	case <-e.changed: e.result <- 1
	case <-time.After(10*time.Second): e.result <- 0
	}
}
func main() {
	e:=&event{changed:make(chan struct{}), result:make(chan int)}
	for range 32 { go e.wait() }
	close(e.changed)
	n:=0
	for range 32 { n+=<-e.result }
	println(n)
}`, "32"},
		{"identity", `
type worker struct { done chan int; factor int }
func(w *worker) send(n int){ w.done<-w.factor*n }
func main(){
	a:=&worker{done:make(chan int),factor:3}
	b:=&worker{done:make(chan int),factor:4}
	go a.send(7)
	go b.send(3)
	x:=<-a.done
	y:=<-b.done
	println(x,y)
}`, "21 12"},
		{"declaration order", `
type worker struct { done chan int; factor, unused int }
func(w *worker) send(n int){ w.done<-w.factor*n }
func next(i *int) int { *i++; return *i }
func main(){
	i:=0
	w:=&worker{unused:next(&i),done:make(chan int),factor:next(&i)}
	go w.send(7)
	x:=<-w.done
	println(x,i)
}`, "14 2"},
		{"entry call", `
type worker struct { done chan int; factor int }
func(w *worker) send(n int){ w.done<-w.factor*n }
func serve(){
	w:=&worker{done:make(chan int),factor:3}
	go w.send(7)
	println(<-w.done)
}
func main(){serve()}`, "21"},
		{"capture", `
import "sync"
type state struct {mu sync.Mutex; sum, step int}
func(s *state) add(n int){ s.mu.Lock(); s.sum+=n; s.mu.Unlock() }
func(s *state) total() int {s.mu.Lock(); defer s.mu.Unlock(); return s.sum}
func main(){
	s:=&state{step:7}
	var wg sync.WaitGroup
	for range 8 { wg.Go(func(){s.add(s.step)}) }
	wg.Wait()
	println(s.total())
}`, "56"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestReceiverInputReject(t *testing.T) {
	for _, tc := range []struct{ name, method, body, want string }{
		{"replace channel", "<-s.done", "go s.work();close(s.done);s.done=make(chan int)", "remain immutable"},
		{"address", "s.done<-s.factor", "go s.work();p:=&s.factor;*p=4;<-s.done", "remain immutable"},
		{"nested write", "s.a[0]=3;s.done<-s.a[0]", "go s.work();<-s.done", "remain immutable"},
		{"closure", "s.done<-s.factor", "go s.work();func(){s.factor++}();<-s.done", "remain immutable"},
		{"tuple", "s.done<-s.factor", "go s.work();s.factor,s.a[0]=1,2;<-s.done", "remain immutable"},
		{"double close", "close(s.done)", "go s.work();go s.work();<-s.done", "exclusive close"},
		{"send after close", "close(s.done)", "go s.work();s.done<-42", "exclusive close"},
		{"escaped callback", "s.done<-s.factor", "use(s.work)", "direct calls or worker launches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type worker struct { done chan int; factor int; a [2]int }
func(s *worker) work(){`+tc.method+`}
func use(f func()){f()}
func main(){
	s:=&worker{done:make(chan int),factor:3,a:[2]int{1,2}}
	`+tc.body+`
}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected %q for %v: %v %s", tc.want, flags, err, out)
				}
			}
		})
	}
}

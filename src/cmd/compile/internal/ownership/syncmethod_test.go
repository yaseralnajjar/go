// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const syncCounter = `package main
import "sync"
type counter struct { mu sync.Mutex; n int }
func (c *counter) add(n int) {
	c.mu.Lock()
	c.n += n
	c.mu.Unlock()
}
func (c *counter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
`

func TestSyncMethods(t *testing.T) {
	for _, tc := range []struct{ name, source, want string }{
		{"distinct callbacks", `
func call(f func(int), n int) { f(n) }
func main() {
	a := new(counter)
	b := &counter{}
	add := a.add
	call(add, 17)
	call(b.add, 25)
	println(a.count(), b.count())
}`, "17 25"},
		{"recursive", `
var a, b counter
func (c *counter) sum(n int) {
	if n > 0 { c.add(n); c.sum(n-1) }
}
func main() {
	a.sum(9)
	b.sum(4)
	println(a.count(), b.count())
}`, "45 10"},
		{"captured", `
func (c *counter) inc() { c.add(1) }
func main() {
	var a counter
	var w sync.WaitGroup
	add := a.add
	for range 16 {
		w.Go(a.inc)
		w.Go(func(){ add(2) })
	}
	w.Wait()
	println(a.count())
}`, "48"},
		{"child workers", `
func (c *counter) handle(done chan int, i int) {
	c.add(i)
	done <- i
}
func (c *counter) run(done chan int, n int) {
	handle := c.handle
	for i := range n { go handle(done, i) }
}
func main() {
	var a counter
	done := make(chan int)
	go a.run(done, 128)
	for range 128 { <-done }
	println(a.count())
}`, "8128"},
		{"nested closure", `
func (c *counter) twice(n int) {
	f := func() { c.add(n) }
	f()
	f()
}
func main() {
	var a counter
	a.twice(21)
	println(a.count())
}`, "42"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", syncCounter+tc.source)
			checkProfiles(t, dir, tc.want+"\n")
		})
	}
}

func TestSyncMethodReject(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"replace", `func main(){a:=new(counter); f:=a.add; a=new(counter); f(1); println(a.count())}`},
		{"closure store", `func main(){a:=new(counter); f:=a.add; func(){a=nil}(); f(1)}`},
		{"rebind", `func main(){var a,b counter; f:=a.add; func(){f=b.add}(); f(1); println(a.count())}`},
		{"nil", `func main(){var a *counter; a.add(1)}`},
		{"alias", `var a counter
func main(){p:=&a; a.add(1); p.add(2); println(a.count())}`},
		{"return", `func(c *counter) leak() *counter {return c}
func main(){var a counter; a.leak().add(1)}`},
		{"replace receiver", `func(c *counter) change(){c=new(counter); c.add(1)}
func main(){var a counter; a.change(); println(a.count())}`},
		{"unguarded", `func(c *counter) set(n int){c.n=n}
func main(){var a counter; a.add(1); a.set(2); println(a.count())}`},
		{"double lock", `func(c *counter) inc(){c.mu.Lock(); c.add(1); c.mu.Unlock()}
func main(){var a counter; a.inc()}`},
		{"child race", `func(c *counter) handle(done chan int){c.n++; done<-1}
func(c *counter) run(done chan int){for range 2 {go c.handle(done)}}
func main(){var a counter; done:=make(chan int); go a.run(done); <-done; <-done; println(a.count())}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", syncCounter+tc.source)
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

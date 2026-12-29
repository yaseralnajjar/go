// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"path/filepath"
	"testing"
)

func TestChannelCloseHandoff(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"seeded", `func finish(c chan<- int) { c <- 2; close(c) }
func main() {
	c := make(chan int, 1)
	c <- 40
	go finish(c)
	n := 0
	for v := range c {
		n += v
	}
	if n == 42 {
		println("pass")
	}
}`},
		{"rendezvous", `func receive(c <-chan int, d chan<- int) {
	sum := 0
	for v := range c {
		sum += v
	}
	d <- sum
}
func finish(c chan int) { defer close(c); c <- 2 }
func main() {
	c := make(chan int)
	d := make(chan int)
	go receive(c, d)
	c <- 40
	go finish(c)
	if <-d == 42 {
		println("pass")
	}
}`},
		{"independent", `func finish(c, d chan int) { close(c); d <- 1; close(d) }
func main() {
	c := make(chan int, 1)
	d := make(chan int, 2)
	select {
	case c <- 40:
	default:
		return
	}
	d <- 1
	go finish(c, d)
	sum := 0
	for n := range c {
		sum += n
	}
	for n := range d {
		sum += n
	}
	if sum == 42 {
		println("pass")
	}
}`},
		{"joined senders", `import "sync"

func finish(c chan<- int) { c <- 6; close(c) }
func main() {
	c := make(chan int, 10)
	var wg sync.WaitGroup
	for i := range 9 {
		wg.Go(func() { c <- i })
	}
	wg.Wait()
	go finish(c)
	sum := 0
	for n := range c {
		sum += n
	}
	if sum == 42 {
		println("pass")
	}
}`},
		{"joined closer", `import "sync"

func main() {
	c := make(chan int, 3)
	var wg sync.WaitGroup
	wg.Go(func() { c <- 1 })
	wg.Wait()
	c <- 2
	wg.Go(func() { defer close(c); c <- 3 })
	wg.Wait()
	n := 0
	for v := range c {
		n = n*10 + v
	}
	if n == 123 {
		println("pass")
	}
}`},
		{"joined pointer reader", `import "sync"

func finish(c chan<- *int) { p := new(42); c <- p; close(c) }
func main() {
	c := make(chan *int, 1)
	var wg sync.WaitGroup
	p := new(1)
	c <- p
	wg.Go(func() {
		q := <-c
		if *q != 1 {
			println("bad")
		}
	})
	wg.Wait()
	go finish(c)
	n := 0
	for v := range c {
		n += *v
	}
	if n == 42 {
		println("pass")
	}
}`},
		{"pointer before launch", `func finish(c chan *int) { close(c) }
func main() {
	c := make(chan *int, 1)
	p := new(42)
	c <- p
	q := <-c
	go finish(c)
	for range c {
		return
	}
	if *q == 42 {
		println("pass")
	}
}`},
		{"same worker on two channels", `func finish(c chan<- int) { close(c) }
func main() {
	a := make(chan int, 1)
	b := make(chan int, 1)
	a <- 22
	go finish(a)
	b <- 20
	go finish(b)
	sum := 0
	for v := range a {
		sum += v
	}
	for v := range b {
		sum += v
	}
	if sum == 42 {
		println("pass")
	}
}`},
		{"deferred closer reads", `func finish(c chan *int, done chan<- int) {
	defer close(c)
	q := <-c
	*q += 2
	c <- q
	done <- 1
}
func main() {
	c := make(chan *int, 1)
	p := new(40)
	c <- p
	done := make(chan int)
	go finish(c, done)
	<-done
	n := 0
	for q := range c {
		n += *q
	}
	if n == 42 {
		println("pass")
	}
}`},
		{"closer reads", `func finish(c chan *int, done chan<- int) { q := <-c; *q += 2; c <- q; close(c); done <- 1 }
func main() {
	c := make(chan *int, 1)
	p := new(40)
	c <- p
	done := make(chan int)
	go finish(c, done)
	<-done
	n := 0
	for q := range c {
		n += *q
	}
	if n == 42 {
		println("pass")
	}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChannelCloseHandoffReject(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"joined too late", `import "sync"
func main(){var wg sync.WaitGroup;c:=make(chan int,2);wg.Go(func(){c<-1});go func(){close(c)}();wg.Wait()}`},
		{"previous wait", `import "sync"
func main(){var wg sync.WaitGroup;c:=make(chan int,2);wg.Go(func(){c<-1});wg.Wait();wg.Go(func(){c<-2});go func(){close(c)}();wg.Wait()}`},
		{"other group", `import "sync"
func main(){var a,b sync.WaitGroup;c:=make(chan int,2);a.Go(func(){c<-1});b.Go(func(){c<-2});b.Wait();go func(){close(c)}();a.Wait()}`},
		{"repeated closer", `func finish(c chan int){close(c)}
func main(){c:=make(chan int,1);c<-1;for range 2{go finish(c)}}`},
		{"reused closer", `func finish(c chan int){close(c)}
func main(){c:=make(chan int,1);d:=make(chan int,1);go finish(c);go finish(d);d<-1}`},
		{"prior close", `import "sync"
func main(){var wg sync.WaitGroup;c:=make(chan int,2);wg.Go(func(){close(c)});wg.Wait();go func(){defer close(c)}()}`},
		{"earlier direct sender", `func main(){c:=make(chan int,2);go func(){c<-1}();go func(){close(c)}()}`},
		{"hidden send in closer", `func finish(c chan int){close(c);if len(c)==0{select{case c<-1:default:}}}
func main(){c:=make(chan int,1);c<-1;go finish(c)}`},
		{"stale pointer wait", `import "sync"
func main(){var wg sync.WaitGroup;c:=make(chan *int,1);p:=new(1);c<-p;wg.Go(func(){q:=<-c;_=*q});go func(){close(c)}();wg.Wait()}`},
		{"later select", `func main(){c:=make(chan int,2);c<-1;go func(){defer close(c)}();select{case c<-2:default:}}`},
		{"later worker", `func main(){c:=make(chan int,2);c<-1;go func(){close(c)}();go func(){c<-2}()}`},
		{"pointer in main", `func main(){c:=make(chan *int,1);p:=new(1);c<-p;go func(){close(c)}();q:=<-c;_=*q}`},
		{"other pointer receiver", `func main(){c:=make(chan *int,1);p:=new(1);c<-p;go func(){q:=<-c;_=*q}();go func(){close(c)}()}`},
		{"pointer in closer", `func finish(c chan *int){close(c);q:=<-c;_=*q}
func main(){c:=make(chan *int,1);p:=new(1);c<-p;go finish(c)}`},
		{"select in closer", `func finish(c chan *int){close(c);select{case q:=<-c:_=*q;default:}}
func main(){c:=make(chan *int,1);go finish(c)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			rejectProfilesWith(t, dir, "exclusive close")
		})
	}
}

func TestChannelCloseHandoffRelease(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		queued     int
	}{
		{"drain", `sum:=0;for p:=range c{sum+=*p};if sum!=42{return}`, 0},
		{"break", `for p:=range c{if *p!=40{return};break}`, 1},
		{"exit", `if len(c)!=2{return}`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func finish(c chan *int, ready chan<- int){
 defer close(c)
 p:=new(2)
 c<-p
 ready<-1
}
func main(){
 c:=make(chan *int,2)
 ready:=make(chan int)
 p:=new(40)
 c<-p
 go finish(c,ready)
 <-ready
 `+tc.body+`
 println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.queued, 0)
			}
		})
	}
}

// Main seeds the channel, a joined group fills it, then the final
// producer takes over. Its first send may have to wait for buffer space.
// The order within the group is unspecified. All later entries are FIFO.
func TestChannelCloseHandoffStream(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "sync"

const tail = 32768

func finish(out chan<- *int) {
	defer close(out)
	for i := range tail {
		p := new(i + 5)
		out <- p
	}
}

func main() {
	out := make(chan *int, 4)
	first := new(1)
	out <- first
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			p := new(i + 2)
			out <- p
		})
	}
	wg.Wait()
	go finish(out)
	n, sum := 0, 0
	for p := range out {
		n++
		if n > 4 && *p != n {
			return
		}
		sum += *p
	}
	if n == tail+4 && sum == n*(n+1)/2 {
		println("ok")
	}
}
`)
	checkProfiles(t, dir, "ok\n")
	checkLedgerOverlay(t, dir, runtimeLedger(t, true), func(input io.Reader) error {
		moves := newChannelMoves(8)
		stats, err := readLifetimeEvents(input, "ok\n", func(g generation, v uint64) {
			if !t.Failed() && (g.id > 4 && v != g.id || g.id <= 4 && (v < 1 || v > 4)) {
				t.Errorf("generation %d retired with value %d", g.id, v)
			}
		}, moves)
		if err != nil {
			return err
		}
		const count = 32768 + 4
		if stats.acquired != count || stats.peakObjects > 6 {
			return fmt.Errorf("unexpected stream ledger %+v", stats)
		}
		return moves.check(count)
	})
}

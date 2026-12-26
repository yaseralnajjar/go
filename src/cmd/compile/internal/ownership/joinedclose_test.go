// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const joinedClose = `package main
import "sync"
func main(){
	var wg sync.WaitGroup
`

func TestJoinedClose(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"buffered", `c:=make(chan int,2);wg.Go(func(){c<-1});wg.Go(func(){c<-2});wg.Wait();close(c);var n int;for v:=range c{n+=v};if n!=3{return}`},
		{"rendezvous", `c:=make(chan int);wg.Go(func(){c<-42});v:=<-c;wg.Wait();close(c);if v!=42{return};for range c{return}`},
		{"registered", `c:=make(chan int,2);wg.Add(2);for i:=range 2{go func(){defer wg.Done();c<-i+1}()};wg.Wait();close(c);var n int;for v:=range c{n+=v};if n!=3{return}`},
		{"reused", `c:=make(chan int,2);wg.Go(func(){c<-1});wg.Wait();wg.Go(func(){c<-2});wg.Wait();close(c);n:=0;for v:=range c{n=10*n+v};if n!=12{return}`},
		{"overlap", `var b sync.WaitGroup;c:=make(chan int,2);wg.Go(func(){c<-1});b.Go(func(){c<-2});b.Wait();wg.Wait();close(c);n:=0;for v:=range c{n+=v};if n!=3{return}`},
		{"independent", `var b sync.WaitGroup;c:=make(chan int,1);d:=make(chan int);wg.Go(func(){c<-3});b.Go(func(){<-d});wg.Wait();close(c);close(d);b.Wait();if <-c!=3{return}`},
		{"range", `c:=make(chan int,257);for i:=range 257{wg.Go(func(){c<-i})};wg.Wait();close(c);n:=0;for v:=range c{n+=v};if n!=32896{return}`},
		{"pointer", `c:=make(chan *int,129);for i:=range 129{wg.Go(func(){p:=new(int);*p=i;c<-p})};wg.Wait();close(c);n:=0;for p:=range c{n+=*p};if n!=8256{return}`},
		{"main pointer", `c:=make(chan *int);wg.Go(func(){p:=new(42);c<-p});p:=<-c;wg.Wait();close(c);if *p!=42{return}`},
		{"worker pointer", `c:=make(chan *int,1);p:=new(42);c<-p;wg.Go(func(){q:=<-c;if *q!=42{println("bad")}});wg.Wait();close(c)`},
		{"select", `c:=make(chan int,1);wg.Go(func(){select{case c<-42:default:}});wg.Wait();close(c);if <-c!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", joinedClose+tc.body+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestJoinedCloseReject(t *testing.T) {
	const scalar = "c:=make(chan int,2);"
	const pointer = "d:=make(chan *int);"
	for _, tc := range []struct{ name, body string }{
		{"before wait", scalar + `wg.Go(func(){c<-1});close(c);wg.Wait()`},
		{"before launch", scalar + `close(c);wg.Go(func(){c<-1});wg.Wait()`},
		{"later phase", scalar + `wg.Go(func(){c<-1});wg.Wait();close(c);wg.Go(func(){c<-2});wg.Wait()`},
		{"old wait", scalar + `wg.Go(func(){c<-1});wg.Wait();wg.Go(func(){c<-2});close(c);wg.Wait()`},
		{"different group", scalar + `var b sync.WaitGroup;wg.Go(func(){c<-1});b.Go(func(){c<-2});wg.Wait();close(c);b.Wait()`},
		{"direct", scalar + `go func(){c<-2}();wg.Go(func(){c<-1});wg.Wait();close(c)`},
		{"two closes", scalar + `wg.Go(func(){c<-1;close(c)});wg.Wait();close(c)`},
		{"sender closes", scalar + `wg.Go(func(){c<-1;close(c)});wg.Go(func(){c<-2});wg.Wait()`},
		{"late send", scalar + `wg.Go(func(){c<-1});wg.Wait();close(c);c<-2`},
		{"late select", scalar + `wg.Go(func(){c<-1});wg.Wait();close(c);select{case c<-2:default:}`},
		{"select", scalar + `wg.Go(func(){select{case c<-1:default:}});close(c);wg.Wait()`},
		{"range sender", scalar + `for i:=range 3{wg.Go(func(){c<-i})};close(c);wg.Wait()`},
		{"overlap at close", scalar + `var b sync.WaitGroup;wg.Go(func(){c<-1});b.Go(func(){c<-2});b.Wait();close(c);wg.Wait()`},
		{"same task early close", scalar + `wg.Go(func(){close(c);c<-1});wg.Wait()`},
		{"refill in range", scalar + `wg.Go(func(){for v:=range c{c<-v}});close(c);wg.Wait()`},
		{"receive after range", pointer + `wg.Go(func(){for p:=range d{_=*p};q:=<-d;_=*q});close(d);wg.Wait()`},
		{"receive after select", pointer + `wg.Go(func(){select{case <-d:q:=<-d;_=*q}});close(d);wg.Wait()`},
		{"pointer after", pointer + `wg.Go(func(){p:=new(int);d<-p});wg.Wait();close(d);q:=<-d;_=*q`},
		{"worker pointer", pointer + `wg.Go(func(){q:=<-d;_=*q});close(d);wg.Wait()`},
		{"late pointer", pointer + `wg.Go(func(){q:=<-d;_=*q});wg.Wait();close(d);go func(){q:=<-d;_=*q}()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", joinedClose+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "cannot prove exclusive close") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("expected close rejection for %v: %v %s", flags, err, out)
				}
			}
		})
	}
}

func TestJoinedCloseVariable(t *testing.T) {
	for _, n := range []int{0, 1, 65, 129} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", joinedClose+fmt.Sprintf(`
	n:=size()
	if n<0 || n>129{return}
	c:=make(chan int,129)
	wg.Add(n)
	for i:=range n{go func(){defer wg.Done();c<-i+1}()}
	wg.Wait()
	close(c)
	sum:=0
	for x:=range c{sum+=x}
	if sum==%d{println("pass")}
}
//go:noinline
func size() int{return %d}
`, n*(n+1)/2, n))
			checkProfiles(t, dir, "pass\n")
		})
	}
}

// Exercise both sides of each join with the stock scheduler and all
// three checked build profiles. A receiver that refills its own channel
// would not qualify as a read-only participant.
func TestJoinedClosePipeline(t *testing.T) {
	for _, path := range []string{"compat/joined.go", "bench/joinrelay/main.go", "bench/streamjoin/main.go", "bench/joinedclose/main.go"} {
		t.Run(path, func(t *testing.T) {
			dir := setup(t)
			src, err := os.ReadFile(filepath.Join("testdata", path))
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "main.go", string(src))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rv_idle has goroutines that wait after they have used an object for the last
// time. An object that nothing uses any more must go away although the goroutine
// does not return.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"time"
)

type item struct {
	v    int
	name [1 << 16]byte
}

// job is so large that it does not live in registers.
type job struct {
	p *item
	n [6]int
}

var gone atomic.Int32

//go:noinline
func newItem(v int) *item {
	p := &item{v: v}
	runtime.SetFinalizer(p, func(*item) { gone.Add(1) })
	return p
}

//go:noinline
func newJob(v int) job { return job{p: newItem(v)} }

//go:noinline
func use(j job) int { return j.p.v }

//go:noinline
func fill(p **item, v int) { *p = newItem(v) }

func pointer(ready, stop chan bool) {
	p := newItem(1)
	ready <- p.v == 1
	<-stop
}

func pointers(jobs chan *item, ready, stop chan bool) {
	for p := range jobs {
		ready <- p.v == 1
	}
}

func structures(jobs chan job, ready, stop chan bool) {
	for j := range jobs {
		ready <- use(j) == 1
	}
}

func result(ready, stop chan bool) {
	ready <- newJob(1).p.v == 1
	<-stop
}

func address(ready, stop chan bool) {
	var p *item
	fill(&p, 1)
	ready <- p.v == 1
	<-stop
}

func main() {
	pointerJobs, jobs := make(chan *item), make(chan job)
	for _, test := range []struct {
		name string
		f    func(ready, stop chan bool)
	}{
		{"pointer in a register", pointer},
		{"result in memory", result},
		{"variable whose address is taken", address},
		{"loop over a channel of pointers", func(ready, stop chan bool) {
			go func() { pointerJobs <- newItem(1) }()
			pointers(pointerJobs, ready, stop)
		}},
		{"loop over a channel of structures", func(ready, stop chan bool) {
			go func() { jobs <- newJob(1) }()
			structures(jobs, ready, stop)
		}},
	} {
		gone.Store(0)
		ready, stop := make(chan bool), make(chan bool)
		go test.f(ready, stop)
		if !<-ready {
			fmt.Println("FAIL:", test.name)
			os.Exit(1)
		}
		for i := 0; i < 200 && gone.Load() == 0; i++ {
			runtime.GC()
			time.Sleep(time.Millisecond)
		}
		if gone.Load() == 0 {
			fmt.Println("the goroutine keeps the object while it waits:", test.name)
		} else {
			fmt.Println("ok:", test.name)
		}
	}
}

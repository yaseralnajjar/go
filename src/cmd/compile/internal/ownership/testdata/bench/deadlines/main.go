// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "time"

const (
	workers = 64
	repeats = 64
)

// The durations vary across workers. No particular order of wakes is
// required. Each worker's sequence must still arrive in order.
func wait(out chan<- int, id int) {
	for i := range repeats {
		time.Sleep(time.Duration(1+id%7) * time.Microsecond)
		out <- id*repeats + i
	}
}

func main() {
	out := make(chan int, 16)
	for id := range workers {
		go wait(out, id)
	}
	var next [workers]int
	for range workers * repeats {
		v := <-out
		if uint(v) >= workers*repeats {
			return
		}
		id := uint(v) / repeats & (workers - 1)
		if next[id] != v%repeats {
			return
		}
		next[id]++
	}
	for _, n := range next {
		if n != repeats {
			return
		}
	}
	println("ok")
}

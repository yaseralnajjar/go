// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const workers, depth = 32, 1024

// Each frame lends an interior pointer to its child and reads the
// same value after returning. The caller's seed survives both descents.
func descend(n int, seed *int) int {
	if n <= 0 {
		return *seed
	}
	var a [128]int
	a[37] = n
	v := descend(n-1, &a[37])
	return v + a[37] + *seed
}

func worker(id int, out chan<- int, resume <-chan int) {
	seed := id
	out <- descend(depth, &seed)
	seed += <-resume
	out <- descend(depth, &seed)
}

func main() {
	out := make(chan int)
	resume := make(chan int)
	for i := range workers {
		go worker(i, out, resume)
	}
	var seen [workers]int
	for phase := range 2 {
		if phase == 1 {
			for range workers {
				resume <- workers
			}
		}
		for range workers {
			n := <-out
			id := uint(n - depth*(depth+1) - phase*workers)
			slot := id & (workers - 1)
			if id != slot || seen[slot] != phase {
				return
			}
			seen[slot]++
		}
	}
	println("ok")
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "time"

const workers, rounds = 32, 64

// Keep the result destinations of each frame live across a suspension.
func wait(n, x int) (int, int) {
	if n == 0 {
		time.Sleep(time.Nanosecond)
		return x + 1, x - 1
	}
	return wait(n-1, x)
}

func worker(id int, out chan<- int) {
	sum := 0
	for i := range rounds {
		a, b := wait(64, i+id)
		sum += 2*a - b
	}
	out <- sum
}

func main() {
	out := make(chan int)
	for i := range workers {
		go worker(i, out)
	}
	sum := 0
	for range workers {
		sum += <-out
	}
	if sum == workers*rounds*(rounds+workers+4)/2 {
		println("ok")
	}
}

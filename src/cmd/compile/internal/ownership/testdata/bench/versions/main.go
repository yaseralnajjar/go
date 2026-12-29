// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Every returned version must remain intact across later publications.
package main

import "example.org/versions/store"

const workers = 12
const rounds = 1 << 12

func update(done chan int) {
	sum := 0
	for i := range rounds * 256 {
		if i&255 != 0 {
			continue
		}
		a := store.Advance()
		b := store.Read()
		if a.Seq != a.Pair[0] || a.Seq+1 != a.Pair[1] || b.Seq <= a.Seq ||
			b.Seq != b.Pair[0] || b.Seq+1 != b.Pair[1] {
			done <- 0
			return
		}
		sum += a.Seq
	}
	done <- sum
}

func main() {
	done := make(chan int)
	for range workers {
		go update(done)
	}
	sum := 0
	for range workers {
		n := <-done
		sum += n
	}
	const count = workers * rounds
	latest := store.Read()
	if latest.Seq == count && sum == count*(count-1)/2 {
		println("ok")
	}
}

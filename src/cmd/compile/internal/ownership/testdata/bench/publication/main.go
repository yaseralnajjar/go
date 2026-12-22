// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Every exchange returns a different record. A simultaneous read can
// see any complete record, including one from a different writer.
package main

import (
	"sync/atomic"

	"example.org/publication/data"
)

type Sample = data.Sample[int]

const workers = 12
const rounds = 1 << 12

func main() {
	var latest atomic.Pointer[Sample]
	latest.Store(&Sample{Pair: [2]int{0, 1}})
	done := make(chan int)
	for id := range workers {
		go func() {
			sum := 0
			for i := range rounds * 256 {
				if i&255 != 0 {
					continue
				}
				n := id*rounds + i/256 + 1
				before := latest.Load()
				old := latest.Swap(&Sample{n, [2]int{n, n + 1}})
				if before.Index != before.Pair[0] || before.Index+1 != before.Pair[1] ||
					old.Index != old.Pair[0] || old.Index+1 != old.Pair[1] {
					done <- -1
					return
				}
				sum += old.Index
			}
			done <- sum
		}()
	}
	sum := 0
	for range workers {
		n := <-done
		if n < 0 {
			println("torn")
		}
		sum += n
	}
	const count = workers * rounds
	if sum+latest.Load().Index == count*(count+1)/2 {
		println("ok")
	}
}

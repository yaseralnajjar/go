// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Each writer retries a conditional update of the same immutable record.
// Every successful update must consume a distinct sequence number.
package main

import "sync/atomic"

const workers = 4
const rounds = 1 << 17

type record struct {
	seq   int
	total int
}

func main() {
	var latest atomic.Value
	latest.Store(&record{})
	first := latest.Load().(*record)
	done := make(chan int)
	for range workers {
		go func() {
			sum := 0
			for range rounds {
				for {
					old := latest.Load().(*record)
					next := old.seq + 1
					if latest.CompareAndSwap(old, &record{next, old.total + next}) {
						sum += next
						break
					}
				}
			}
			done <- sum
		}()
	}
	sum := 0
	for range workers {
		sum += <-done
	}
	last := latest.Load().(*record)
	const count = workers * rounds
	if first != last && first.seq == 0 && last.seq == count && last.total == sum && sum == count*(count+1)/2 {
		println("ok")
	}
}

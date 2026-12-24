// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Concurrent producers publish typed replies through one bounded queue.
// Consumers must see each field from the same message regardless of order.
package main

const workers = 4
const rounds = 1 << 14

type result struct {
	value any
	err   error
}

type sample struct {
	id     int
	square int64
}

func main() {
	results := make(chan result, 32)
	for worker := range workers {
		go func() {
			for i := range rounds {
				id := worker*rounds + i + 1
				results <- result{sample{id, int64(id) * int64(id)}, nil}
			}
		}()
	}
	const n = workers * rounds
	var sum, squares int64
	for range n {
		r := <-results
		s, ok := r.value.(sample)
		if !ok || r.err != nil || int64(s.id)*int64(s.id) != s.square {
			return
		}
		sum += int64(s.id)
		squares += s.square
	}
	if sum == n*(n+1)/2 && squares == n*(n+1)*(2*n+1)/6 {
		println("ok")
	}
}

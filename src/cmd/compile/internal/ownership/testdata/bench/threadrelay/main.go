// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	warmup = 1 << 20
	rounds = 1 << 14
)

type token struct {
	id, count int
}

func relay(q chan *token, done chan int, n int) {
	for i := range warmup {
		n += i
	}
	for range rounds {
		p := <-q
		p.count++
		q <- p
	}
	done <- n
}

func main() {
	q := make(chan *token, 4)
	done := make(chan int)
	for i := range 4 {
		p := new(token)
		p.id = i
		q <- p
	}
	for i := range 4 {
		go relay(q, done, i)
	}
	total := 0
	for range 4 {
		total += <-done
	}
	if total != 2*warmup*(warmup-1)+6 {
		return
	}
	var seen [4]bool
	steps := 0
	for range 4 {
		p := <-q
		id := p.id
		if id < 0 || id >= 4 || seen[id] {
			return
		}
		seen[id] = true
		steps += p.count
	}
	if steps == 4*rounds {
		println("ok")
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	width  = 2048
	steps  = 1 << 20
	rounds = steps / width
)

type page [width]int

// Read the seed at launch, then replace its slot before processing
// the batch. Transfer the updated page back without copying it.
func accumulate(p *page, seed int, out chan<- *page) {
	p[0] = 0
	for i := range steps {
		p[i&(width-1)] += i + seed
	}
	out <- p
}

func main() {
	out := make(chan *page, 2)
	p := new(page)
	q := new(page)
	p[0] = 1
	q[0] = 2
	go accumulate(p, p[0], out)
	go accumulate(q, q[0], out)
	go accumulate(new(page), 3, out)
	go accumulate(new(page), 4, out)

	// Check every position independently of the completion order.
	const base = width * rounds * (rounds - 1) / 2
	var seen [4]bool
	for range 4 {
		r := <-out
		seed := (r[0] - base) / rounds
		if seed < 1 || seed > 4 || seen[seed-1] {
			return
		}
		seen[seed-1] = true
		for i := range width {
			if r[i] != base+rounds*(seed+i) {
				return
			}
		}
	}
	println("ok")
}

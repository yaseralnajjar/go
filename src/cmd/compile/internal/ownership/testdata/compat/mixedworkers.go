// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Compare two overlapping streams against a serial histogram after
// every join. The streams vary independently and can both be empty.
package main

import "sync"

type stream struct {
	bins *[16]int
	next *stream
}

func main() {
	x := &stream{bins: new([16]int)}
	y := &stream{bins: new([16]int), next: x}
	x.next = y

	var mu sync.Mutex
	var wg sync.WaitGroup
	var wantX, wantY [16]int
	for round := range 64 {
		left := uint8(round) & 7
		right := int8(round>>3) - 2
		if right > 5 {
			return
		}

		for i := range left {
			wg.Go(func() {
				mu.Lock()
				x.next.bins[(int(i)+round)&15] += int(i) + 1
				mu.Unlock()
			})
		}
		for i := range right {
			wg.Go(func() {
				wg.Go(func() {
					mu.Lock()
					y.next.bins[(int(i)+7)&15] += int(i) * int(i)
					mu.Unlock()
				})
			})
		}
		wg.Wait()

		for i := 0; i < int(left); i++ {
			wantY[(i+round)&15] += i + 1
		}
		for i := 0; i < int(right); i++ {
			wantX[(i+7)&15] += i * i
		}
		for i := range 16 {
			if x.bins[i] != wantX[i] || y.bins[i] != wantY[i] {
				return
			}
		}
	}
	println("ok")
}

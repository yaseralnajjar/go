// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const rounds = 1 << 22

// Each task advances one independent stream. The second batch starts
// from the values delivered by the first, regardless of arrival order.
func main() {
	var wg sync.WaitGroup
	state := []uint64{7, 11, 13, 17}
	for i, seed := range state {
		wg.Go(func() {
			x := seed
			for range rounds {
				x = 6364136223846793005*x + 1442695040888963407
			}
			state[i] = x
		})
	}
	wg.Wait()
	for i, seed := range state {
		wg.Go(func() {
			x := seed
			for range rounds {
				x = 6364136223846793005*x + 1442695040888963407
			}
			state[i] = x
		})
	}
	wg.Wait()
	// Expected states after 2*rounds steps, computed by squaring
	// the affine recurrence modulo 2⁶⁴.
	if state[0] == 0x93b24d5160800007 &&
		state[1] == 0xc833bf82880000b &&
		state[2] == 0x48ebb34b8c80000d &&
		state[3] == 0xc1bca1f254800011 {
		println("ok")
	}
}

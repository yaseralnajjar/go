// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Fit four constant least-squares models by gradient descent. Generate
// the same observations on each pass so the reference mean is exact.
package main

const samples = 1 << 20

func fit(out chan<- int, offset int) {
	estimate := 0.0
	change := 1.0
	// Every observation is positive. A half step from below approaches
	// the mean monotonically. Termination depends on the residual.
	for change > 1e-6 {
		residual := 0.0
		for i := range samples {
			value := float64(offset) + float64(i%1024)/1024
			residual += value - estimate
		}
		change = residual / (2 * samples)
		estimate += change
	}
	out <- int(estimate * 1024)
}

func main() {
	out := make(chan int, 4)
	for i := range 4 {
		go fit(out, i+1)
	}
	total := 0
	for range 4 {
		v := <-out
		total += v
	}
	// The scaled mean of each series is 1024*offset + 511.5.
	if total == (1+2+3+4)*1024+4*511 {
		println("ok")
	}
}

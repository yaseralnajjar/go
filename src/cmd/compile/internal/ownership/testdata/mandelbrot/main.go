// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command mandelbrot writes a grayscale image in binary PGM format.
package main

import (
	"syscall"

	"example.org/mandelbrot/escape"
)

const (
	width   = 512
	height  = 384
	workers = 4
)

type row struct {
	index  int
	pixels [width]byte
}

func render(jobs <-chan int, results chan<- *row) {
	for j := range jobs {
		r := new(row)
		r.index = j
		y := float64(2*j+1-height) * 1.5 / width
		for i := range r.pixels {
			x := float64(2*i+1-width)*1.5/width - 0.5
			value := escape.Shade(x, y)
			r.pixels[i] = value
		}
		results <- r
	}
}

func writeAll(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func main() {
	jobs := make(chan int, workers)
	results := make(chan *row, workers)
	for range workers {
		go render(jobs, results)
	}
	var image [height][width]byte
	for j := range workers {
		jobs <- j
	}
	for i := range height {
		r := <-results
		j := r.index
		if j < 0 || j >= len(image) {
			return
		}
		copy(image[j][:], r.pixels[:])
		if i+workers < height {
			jobs <- i + workers
		}
	}
	close(jobs)
	if !writeAll([]byte("P5\n512 384\n255\n")) {
		println("mandelbrot: write failed")
		return
	}
	for i := range image {
		if !writeAll(image[i][:]) {
			println("mandelbrot: write failed")
			return
		}
	}
}

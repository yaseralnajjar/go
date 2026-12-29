// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Each observation must describe one publication, even if another
// worker replaces the entire sample between Publish and Load.
package main

import "example.org/guardcopy/leaf"

const workers = 12

func update(done chan int, id int) {
	var sample leaf.Sample
	for i := range 1 << 20 {
		if i&255 != 0 {
			continue
		}
		n := id + i + 1
		sample.Seq = n
		sample.Values[0].First = n
		sample.Values[0].Last = n + 1
		leaf.Publish(sample)
		s, r, seq := leaf.Load()
		if s.Seq != seq || s.Values[0].First != seq || s.Values[0].Last != seq+1 ||
			s.Values[1].First != seq || s.Values[1].Last != seq+1 || r.First != seq || r.Last != seq+1 {
			done <- 0
			return
		}
	}
	done <- 1
}

func main() {
	done := make(chan int)
	for i := range workers {
		go update(done, i)
	}
	ok := 0
	for range workers {
		n := <-done
		ok += n
	}
	if ok == workers {
		println("ok")
	}
}

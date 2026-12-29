// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Visit the survivors of a deletion pass. Summing all the keys makes
// the check independent of iteration order.
func main() {
	const size = 4096
	const rounds = 1024
	set := map[int]struct{}{}
	for k := range size {
		set[k] = struct{}{}
	}
	for i := range size / 2 {
		delete(set, 2*i)
	}
	sum := 0
	for range rounds {
		for k := range set {
			sum += k
		}
	}
	if len(set) == size/2 && sum == rounds*(size/2)*(size/2) {
		println("ok")
	}
}

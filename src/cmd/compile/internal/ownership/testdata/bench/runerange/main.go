// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const sample = "a€😀"

func main() {
	b := make([]byte, 8192)
	for i := range b {
		b[i] = sample[i&(len(sample)-1)]
	}
	s := string(b)
	const iterations = 2048
	sum := 0
	for range iterations {
		for _, r := range s {
			sum += int(r)
		}
	}
	if sum == iterations*(8192/len(sample))*int('a'+'€'+'😀') {
		println("ok")
	}
}

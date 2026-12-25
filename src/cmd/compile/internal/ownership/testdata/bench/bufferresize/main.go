// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type buffer struct {
	data []byte
}

// Grow keeps all preceding bytes while changing the owner of the
// backing array. Use a fixed increment so every run copies the same
// number of bytes, independently of the runtime's append policy.
func (b *buffer) Grow(size int) {
	if len(b.data) < size {
		next := make([]byte, size)
		copy(next, b.data)
		b.data = next
	}
}

func main() {
	const rounds, steps = 48, 137
	total := 0
	for range rounds {
		var b buffer
		for size := 4096; size <= 4096+(steps-1)*512; size += 512 {
			b.Grow(size)
			if len(b.data) != size {
				return
			}
			if len(b.data) > 0 {
				b.data[0]++
				total += int(b.data[0])
			}
		}
	}
	if total == rounds*steps*(steps+1)/2 {
		println("ok")
	}
}

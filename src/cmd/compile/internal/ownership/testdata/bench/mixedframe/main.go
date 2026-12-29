// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const capacity = 184
const calls = 10000

func factory() []byte          { return make([]byte, 0, capacity) }
func pointer() *[capacity]byte { return new([capacity]byte) }

//go:noinline
func mixed(v byte) int {
	p := pointer()
	s := factory()
	p[capacity-1] = v
	return int(p[capacity-1]) + cap(s)
}

//go:noinline
func pointerValue(v byte) int {
	p := pointer()
	p[capacity-1] = v
	return int(p[capacity-1])
}

//go:noinline
func sliceCap() int {
	s := factory()
	return cap(s)
}

//go:noinline
func separate(v byte) int { return pointerValue(v) + sliceCap() }

//go:noinline
func iterations() int { return calls }

func main() {
	total := 0
	expected := 0
	for i := range iterations() {
		total += mixed(byte(i))
		expected += capacity + int(byte(i))
	}
	if total == expected {
		println("ok")
	}
}

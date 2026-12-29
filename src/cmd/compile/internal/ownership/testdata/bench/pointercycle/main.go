// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type item struct{ key, value int }

//go:noinline
func process(rounds int) int {
	list := make([]*item, 0, 256)
	total := 0
	for r := range rounds {
		for i := range 4096 {
			list = append(list, &item{key: i, value: r})
		}
		for i := range list {
			v := list[i]
			list[i] = &item{key: v.key, value: v.value + 1}
		}
		for _, v := range list {
			total += v.key + v.value
		}
		list = list[:0]
	}
	return total
}

func main() {
	const rounds, n = 128, 4096
	if process(rounds) == rounds*n*(n+rounds)/2 {
		println("ok")
	}
}

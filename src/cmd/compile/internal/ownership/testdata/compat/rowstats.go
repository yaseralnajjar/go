// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"example.org/ownership-compatibility/buckets"
	"golang.org/x/exp/constraints"
)

func record[T constraints.Integer](size *int, digest *T, n int) {
	*size += n
	*digest += T(n)
}

func collect(out chan int, n int) {
	var rows [2]buckets.Count
	i, j := n&1, (n>>1)&1
	p := &rows[i]
	record(&p.Bytes, &rows[j].Digest, 7)
	ok := rows[i].Bytes == 7 && rows[1-i].Bytes == 0 &&
		rows[j].Digest == 7 && rows[1-j].Digest == 0
	result := 0
	if ok {
		result = 1
	}
	out <- result
}

func main() {
	out := make(chan int)
	go collect(out, 0)
	go collect(out, 1)
	go collect(out, 2)
	go collect(out, 3)
	if <-out+<-out+<-out+<-out == 4 {
		println("ok")
	}
}

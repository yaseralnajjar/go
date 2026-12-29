// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Pools checks sync.Pool, whose slots keep the two words of an interface as two
// pointers, and sync.Once functions.
package main

import (
	"bytes"
	"sync"

	"progs/live"
)

type item struct {
	v    int
	next *item
	data []byte
}

var items = sync.Pool{New: func() any { return new(item) }}

var buffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func use(v int) int {
	p := items.Get().(*item)
	p.v = v
	p.data = append(p.data[:0], byte(v))
	p.next = &item{v: 1}
	n := p.v + p.next.v + len(p.data)
	p.next = nil
	items.Put(p)
	return n
}

func round(i int) {
	live.Check(use(i) == i+2, "object from a pool")

	// Several goroutines take from the local queues of each other.
	var wg sync.WaitGroup
	for j := range 4 {
		wg.Go(func() {
			var all [8]*bytes.Buffer
			for k := range all {
				b := buffers.Get().(*bytes.Buffer)
				b.Reset()
				b.WriteByte(byte(j))
				b.WriteByte(byte(k))
				all[k] = b
			}
			for k, b := range all {
				live.Check(b.Len() == 2 && b.Bytes()[0] == byte(j) && b.Bytes()[1] == byte(k), "buffer in use twice")
				buffers.Put(b)
			}
		})
	}
	wg.Wait()

	n := 0
	once := sync.OnceValue(func() *item {
		n++
		return &item{v: i}
	})
	a, b := once(), once()
	live.Churn()
	live.Check(a == b && a.v == i && n == 1, "OnceValue")
}

func main() { live.Main("pools", round) }

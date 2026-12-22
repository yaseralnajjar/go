// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Record the same critical sections in an append log and a linked
// stack. Both traversals must reproduce lock order, independent of
// the order in which workers were launched or acknowledged.
package main

import "sync"

type node struct {
	n    int
	next *node
}

func main() {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var newest *node
	var log []int
	var count int
	for range 16 {
		wg.Go(func() {
			mu.Lock()
			count++
			newest = &node{count, newest}
			log = append(log, count)
			mu.Unlock()
		})
	}
	wg.Wait()
	for i, v := range log {
		if v != i+1 {
			return
		}
	}
	for n := newest; n != nil; n = n.next {
		if n.n != count {
			return
		}
		count--
	}
	if count == 0 && len(log) == 16 {
		println("ok")
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const tasks = 4097

func main() {
	var wg sync.WaitGroup
	var result [tasks]int
	for i := range tasks {
		wg.Go(func() {
			result[i] = 17*i + 1
		})
	}
	wg.Wait()
	for i, v := range result {
		if v != 17*i+1 {
			return
		}
	}
	println("ok")
}

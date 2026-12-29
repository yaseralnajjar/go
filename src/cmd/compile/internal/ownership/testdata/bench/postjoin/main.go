// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

func main() {
	const workers, rounds = 129, 64
	var group sync.WaitGroup
	var result [workers]int32
	total := 0
	for round := range rounds {
		for i := range workers {
			group.Go(func() { result[i] = int32(round*workers + i) })
		}
		group.Wait()
		for i, v := range result {
			if int(v) != round*workers+i {
				return
			}
			total += int(v)
		}
	}
	if total == workers*rounds*(workers*rounds-1)/2 {
		println("ok")
	}
}

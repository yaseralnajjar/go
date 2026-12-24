// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Reuse a private buffer per producer. The order of arrival is arbitrary.
package main

import (
	"sync"

	"example.org/ownership-compatibility/events"
)

func main() {
	var stream events.Stream
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			record := []byte(`{"source":0,"status":0}`)
			record[10] = '0' + byte(worker)
			for i := range 4096 {
				record[21] = '0' + byte(i%10)
				stream.Observe(record)
				if i%16 == 0 {
					stream.Observe(record[:22])
				}
			}
		})
	}
	group.Wait()
	counts := stream.Snapshot()
	// The checksum is independent of arrival order.
	if counts.Accepted == 32768 && counts.Rejected == 2048 && counts.Sum == 8113913143910785806 {
		println("ok")
	}
}

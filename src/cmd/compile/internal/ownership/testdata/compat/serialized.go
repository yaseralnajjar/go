// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Produce the same stream as observed.go with a fresh encoded object
// for each event. Both the digest and the final report are independent
// of the order in which producers reach the shared accumulator.
package main

import (
	"encoding/json"
	"sync"

	"example.org/ownership-compatibility/events"
)

type event struct {
	Source int `json:"source"`
	Status int `json:"status"`
}

func main() {
	var stream events.Stream
	var group sync.WaitGroup
	for worker := range 8 {
		group.Go(func() {
			for i := range 4096 {
				record, err := json.Marshal(event{worker, i % 10})
				if err != nil {
					return
				}
				stream.Observe(record)
				if i%16 == 0 && len(record) > 0 {
					stream.Observe(record[:len(record)-1])
				}
			}
		})
	}
	group.Wait()
	counts := stream.Snapshot()
	report, err := json.Marshal(counts)
	if err == nil && string(report) == `{"Accepted":32768,"Rejected":2048,"Sum":8113913143910785806}` {
		println("ok")
	}
}

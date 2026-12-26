// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const trips = 1 << 17

func main() {
	var wg sync.WaitGroup
	request := make(chan struct{})
	reply := make(chan struct{})
	stop := make(chan struct{})
	wg.Go(func() {
		for i := range trips + 1 {
			select {
			case <-stop:
				if i == trips {
					println("ok")
				}
				return
			case <-request:
				reply <- struct{}{}
			}
		}
	})
	for range trips {
		request <- struct{}{}
		<-reply
	}
	close(stop)
	wg.Wait()
}

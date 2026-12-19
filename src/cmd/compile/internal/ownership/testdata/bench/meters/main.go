// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/meters/leaf"

const samples = 1 << 16

func stream(data chan<- leaf.Packet, stop <-chan struct{}, done chan<- int) {
	for i := range 2 * samples {
		station, sensor := i>>4&63, i&15
		n := int32(station) - int32(sensor)
		p := leaf.Packet{0, byte(station), 0, byte(sensor), byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
		select {
		case data <- p:
		case <-stop:
			done <- i
			return
		}
	}
	done <- 2 * samples
}

func main() {
	data := make(chan leaf.Packet, 8)
	stop := make(chan struct{})
	done := make(chan int)
	go stream(data, stop, done)
	m := make(map[leaf.Key]leaf.Stats)
	for range samples {
		p := <-data
		leaf.Record(m, p)
	}
	close(stop)
	n := <-done
	if n < samples || n > samples+8 || len(m) != 1024 {
		return
	}
	for k, v := range m {
		if v.Count != samples/1024 || v.Sum != int32(v.Count)*(int32(k.Station)-int32(k.Sensor)) {
			return
		}
	}
	println("ok")
}

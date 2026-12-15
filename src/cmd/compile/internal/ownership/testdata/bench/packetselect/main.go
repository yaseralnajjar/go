// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/binary"
	"example.org/packetselect/frame"
)

const count = 1 << 15

func check(a, b <-chan *frame.Frame, result chan<- int) {
	total := 0
	for i := range count + 1 {
		select {
		case p, ok := <-a:
			if !ok {
				break
			}
			if p.Number != i || p.Last != (i == count-1) {
				total--
			}
			p.Data = append(p.Data, 1, 2)
			total += int(binary.LittleEndian.Uint16(p.Data)) + int(p.Data[3])
		case p, ok := <-b:
			if !ok {
				break
			}
			if p.Number != i || p.Last != (i == count-1) {
				total--
			}
			p.Data = append(p.Data, 2)
			total += int(binary.LittleEndian.Uint16(p.Data)) + int(p.Data[2])
		}
	}
	result <- total
}

func main() {
	a := make(chan *frame.Frame)
	b := make(chan *frame.Frame)
	result := make(chan int)
	go check(a, b, result)
	for i := range count {
		p := frame.New(i, i == count-1)
		data := p.Data
		binary.LittleEndian.PutUint16(data, uint16(i))
		select {
		case a <- p:
		case b <- p:
		}
	}
	close(a)
	close(b)
	got := <-result
	if got == count*(count-1)/2+2*count {
		println("ok")
	}
}

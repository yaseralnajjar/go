// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

const workers, rounds = 32, 4096

func format(id int, out chan<- int) {
	var b strings.Builder
	total := 0
	for i := range rounds {
		b.Reset()
		b.WriteString("user/")
		b.WriteByte(byte(id))
		n, err := b.WriteRune('🌍')
		if err != nil || n != 4 {
			out <- -1
			return
		}
		b.WriteByte(byte(i))
		label := b.String()
		b.Reset()
		b.WriteString("discarded")
		if len(label) != 11 || label[5] != byte(id) || label[10] != byte(i) || label[6] != 240 {
			out <- -1
			return
		}
		total += int(label[10])
	}
	out <- total
}

func main() {
	out := make(chan int, 8)
	for i := range workers {
		go format(i, out)
	}
	total := 0
	for range workers {
		total += <-out
	}
	if total == workers*rounds*255/2 {
		println("ok")
	}
}

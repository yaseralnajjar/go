// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"fmt"
	"io"
)

func main() {
	const records = 1 << 17
	w := bufio.NewWriter(io.Discard)
	total := 0
	for i := range records {
		n, err := fmt.Fprintln(w, "event", i, i%2 == 0)
		if err != nil {
			return
		}
		total += n
	}
	// Every record has three separators (including the newline).
	// Each decimal position beyond the first starts at a power of ten.
	digits := records
	for place := 10; place < records; place *= 10 {
		digits += records - place
	}
	want := digits + records*(len("event")+3) + records/2*(len("true")+len("false"))
	if w.Flush() == nil && total == want {
		println("ok")
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func main() {
	const text = "Content-ΣK ǆ\xff!"
	count := 0
	for range 1 << 16 {
		lower := strings.ToLower(text)
		upper := strings.ToUpper(text)
		title := strings.ToTitle(text)
		if lower == "content-σk ǆ�!" && upper == "CONTENT-ΣK Ǆ�!" && title == "CONTENT-ΣK ǅ�!" {
			count++
		}
	}
	if count == 1<<16 {
		println("ok")
	}
}

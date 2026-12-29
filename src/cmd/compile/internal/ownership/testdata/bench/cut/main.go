// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func main() {
	key := "Content-Type"
	header := key + ": text/plain; charset=utf-8"
	for range 1 << 18 {
		name, value, ok := strings.Cut(header, ": ")
		media, params, found := strings.Cut(value, "; ")
		charset, valid := strings.CutPrefix(params, "charset=")
		if !ok || !found || !valid || media != "text/plain" || charset != "utf-8" || name != key {
			return
		}
	}
	println("ok")
}

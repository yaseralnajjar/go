// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func main() {
	const input = "user=amy&team=compiler&year=2026&project=go"
	for range 100_000 {
		text := strings.ReplaceAll(input, "&", ", ")
		if text != "user=amy, team=compiler, year=2026, project=go" {
			return
		}
	}
	println("ok")
}

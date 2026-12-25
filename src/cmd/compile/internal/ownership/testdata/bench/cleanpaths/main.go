// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "path"

// Exercise both the borrowed prefix and the rewritten path, including
// parent traversal above a root and an unresolved relative prefix.
func main() {
	const rounds = 16384
	count := 0
	for range rounds {
		a := path.Clean("/v1/accounts/42/items")
		b := path.Clean("/v1//accounts/./42/orders/../items/")
		c := path.Clean("/../../v1/accounts/42/items")
		d := path.Clean("../assets/../../static/./logo.svg")
		if a == "/v1/accounts/42/items" && a == b && a == c && d == "../../static/logo.svg" {
			count++
		}
	}
	if count == rounds {
		println("ok")
	}
}

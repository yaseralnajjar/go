// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Exercise both tables from the actual standard library. Each removed
// setting carries a predicate as well as its name and release number.
package main

import "internal/godebugs"

func main() {
	if len(godebugs.All) == 0 || len(godebugs.Removed) == 0 {
		return
	}
	for _, entry := range godebugs.All {
		info := godebugs.Lookup(entry.Name)
		if info == nil || info.Package != entry.Package || info.Changed != entry.Changed {
			return
		}
	}
	for _, entry := range godebugs.Removed {
		if godebugs.Lookup(entry.Name) != nil {
			return
		}
	}
	println("ok")
}

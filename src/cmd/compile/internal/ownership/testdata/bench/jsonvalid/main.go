// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "encoding/json"

// Validate a stream of records. Alternate complete and truncated input
// so a scanner that accepts every document cannot pass the check.
func main() {
	record := []byte(`{"station":"Zürich","data":[1.25e-3,null,true],"label":"a\tb"}`)
	valid := 0
	for i := range 65536 {
		if i&1 == 0 {
			record[len(record)-1] = '}'
		} else {
			record[len(record)-1] = ' '
		}
		if json.Valid(record) {
			valid++
		}
	}
	if valid == 32768 {
		println("ok")
	}
}

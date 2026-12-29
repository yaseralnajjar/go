// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"fmt"
	"time"
)

func main() {
	t := time.Unix(0, 0).UTC()
	if fmt.Sprint(time.Millisecond) == "1ms" && t.Format(time.RFC3339) == "1970-01-01T00:00:00Z" {
		println("ok")
	}
}

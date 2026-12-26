// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"io/fs"
	"os"
	"syscall"
)

func main() {
	var stat syscall.Stat_t
	if syscall.Stat(".", &stat) != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return
	}
	if info, err := os.Stat("."); err == nil && info.Mode().IsDir() && fs.ValidPath(".") && syscall.Getpid() > 0 {
		println("ok")
	}
}

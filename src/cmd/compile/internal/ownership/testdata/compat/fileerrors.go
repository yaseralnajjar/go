// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"errors"
	"io/fs"
	"syscall"
)

var missing = fs.ErrNotExist

func main() {
	if errors.Is(syscall.ENOENT, missing) && !errors.Is(missing, syscall.ENOENT) && errors.Is(syscall.ENOSYS, errors.ErrUnsupported) && syscall.EAGAIN.Temporary() && syscall.ETIMEDOUT.Timeout() {
		println("ok")
	}
}

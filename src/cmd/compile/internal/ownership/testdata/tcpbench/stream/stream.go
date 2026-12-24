// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package stream adapts descriptors to the io.Reader contract.
package stream

import (
	"io"
	"syscall"
)

type input struct{ fd int }

// Stdin supplies the process input used to signal listener shutdown.
var Stdin = &input{fd: 0}

func (s *input) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return Read(s.fd, p)
}

// Read retries interrupted calls and translates a successful empty
// read on a nonempty buffer to io.EOF.
func Read(fd int, p []byte) (int, error) {
	for {
		n, err := syscall.Read(fd, p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

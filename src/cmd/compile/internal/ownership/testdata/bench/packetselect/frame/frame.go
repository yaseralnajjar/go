// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package frame

type Frame struct {
	Number int
	Data   []byte
	Last   bool
}

func New(n int, last bool) *Frame {
	return &Frame{Number: n, Data: make([]byte, 2, 4), Last: last}
}

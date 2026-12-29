// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

type Message struct {
	Sequence int
	Data     []byte
}

func New() *Message {
	return &Message{Data: make([]byte, 2, 4)}
}

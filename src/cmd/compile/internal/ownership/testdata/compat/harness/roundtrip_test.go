// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package harness

import (
	"encoding/binary"
	"testing"
	"unicode"
)

func store(dst []byte, x uint32) { binary.BigEndian.PutUint32(dst, x) }

func TestRoundTrip(t *testing.T) {
	buf := make([]byte, 5)
	store(buf[1:], 0x01020304)
	if buf[0] != 0 || binary.BigEndian.Uint32(buf[1:]) != 0x01020304 {
		t.Fail()
	}
}

func TestGraphic(t *testing.T) {
	if !unicode.IsGraphic('\u2002') || unicode.IsPrint('\u2002') || !unicode.IsPunct('、') {
		t.Fail()
	}
}

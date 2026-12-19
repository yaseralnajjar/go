// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
)

func TestFileErrorTable(t *testing.T) {
	names := map[int]string{1: "first", 9: "repeated", 10: "repeated", 256: "embedded\x00byte", maxErrno: "last"}
	data := []byte(packErrnos(names))
	lo := 2 * (maxErrno + 1)
	for n := 1; n <= maxErrno; n++ {
		if int(binary.LittleEndian.Uint16(data[2*(n-1):])) != lo {
			t.Fatalf("missing record %d", n)
		}
		hi := int(binary.LittleEndian.Uint16(data[2*n:]))
		if hi <= lo+2 || hi > len(data) {
			t.Fatalf("bad interval for %d: [%d,%d)", n, lo, hi)
		}
		tag := string(data[lo : lo+2])
		if tag != errnoTag(n) || int(binary.LittleEndian.Uint16(data[lo:])) != n {
			t.Fatalf("tag %q for %d", tag, n)
		}
		want := names[n]
		if want == "" {
			want = "errno " + strconv.Itoa(n)
		}
		if got := string(data[lo+2 : hi]); got != want {
			t.Fatalf("message for %d = %q, want %q", n, got, want)
		}
		lo = hi
	}
	if lo != len(data) {
		t.Fatalf("unused tail %d", len(data)-lo)
	}
	if packErrnos(map[int]string{7: strings.Repeat("x", 1<<16)}) != "" {
		t.Fatal("accepted overflowing offset")
	}
}

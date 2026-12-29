// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package decimal_test

import (
	"internal/strconv/decimal"
	"strconv"
	"testing"
)

func TestFormat(t *testing.T) {
	check := func(u uint64) {
		t.Helper()
		got := decimal.Format(u, false)
		if want := strconv.FormatUint(u, 10); got != want {
			t.Errorf("unsigned %d: got %q, want %q", u, got, want)
		}
		got = decimal.Format(u, int64(u) < 0)
		if want := strconv.FormatInt(int64(u), 10); got != want {
			t.Errorf("signed %d: got %q, want %q", int64(u), got, want)
		}
	}
	for i := range 64 {
		u := uint64(1) << i
		for _, v := range []uint64{u - 1, u, u + 1} {
			check(v)
			check(-v)
		}
	}
	for u := uint64(1); ; u *= 10 {
		for _, v := range []uint64{u - 1, u, u + 1} {
			check(v)
			check(-v)
		}
		if u > ^uint64(0)/10 {
			break
		}
	}
}

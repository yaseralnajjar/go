// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

func TestCursorFieldSpaceLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", fieldSpaceProgram(t))
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		t.Logf("field space %+v", stats)
		// Each iteration produces three owned strings. Only the two
		// modified inputs need scratch buffers. The final scratch
		// buffer can coexist with all three results during transfer.
		if err == nil && (stats.acquired != 5*32768 || stats.peakObjects > 4 || stats.peakBytes > 128) {
			return fmt.Errorf("unexpected field storage %+v", stats)
		}
		return err
	})
}

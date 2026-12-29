// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"os"
	"testing"
)

func TestCursorPathLedger(t *testing.T) {
	dir := setup(t)
	src, err := os.ReadFile("testdata/bench/cleanpaths/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	checkLedgerProfiles(t, dir, func(r io.Reader) error {
		stats, err := readLedger(r, "ok\n", func(generation, uint64) {})
		t.Logf("paths %+v", stats)
		if err == nil && (stats.acquired != 7*16384 || stats.peakObjects > 5 || stats.peakBytes > 128) {
			return fmt.Errorf("unexpected path storage %+v", stats)
		}
		return err
	})
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// The call is the last direct use of the slice. A release at the call
// instead of after the write would retire the original key.
func TestElementLookupLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", elementSearch)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() {
	for i := range 64 {
		a := make([]leaf.Row, 4097)
		a[0].Key = i + 1
		if p := leaf.Search(i + 1, a); p != nil {
			p.Key++
		}
	}
	println("ok")
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "ok\n", func(g generation, key uint64) {
			if g.size != 4097*16 || key != g.id+1 {
				t.Errorf("retired %+v with key %d, want %d", g, key, g.id+1)
			}
		})
		if err != nil || stats.acquired != 64 || stats.peakObjects != 1 {
			return fmt.Errorf("ledger %+v: %v", stats, err)
		}
		return nil
	})
}

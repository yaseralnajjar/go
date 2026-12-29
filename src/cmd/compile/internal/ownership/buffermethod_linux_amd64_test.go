// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"testing"
)

// Growth temporarily needs both arrays. Each previous generation must
// be retired before the next allocation, even when the header changes
// only on one arm of a branch.
func TestRecordBufferMethodGrowthLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "storage/buffer.go", bufferMethods)
	write(t, dir, "main.go", `package main
import "example.org/check/storage"
func main() {
	var b storage.Buffer
	for i := 9001; i < 9258; i++ {
		b.Grow(i)
		if len(b.Data) != i { return }
		if len(b.Data) > 0 { b.Data[0]++ }
	}
	if len(b.Data) > 0 && b.Data[0] == 1 { println("done") }
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(g generation, value uint64) {
			if g.size != 9000+g.id || value != uint64(byte(g.id)) {
				t.Errorf("retired generation %+v with value %d", g, value)
			}
		})
		if err == nil && (stats.acquired != 257 || stats.released != 257 || stats.peakObjects != 2 || stats.peakBytes != 9256+9257) {
			return fmt.Errorf("unexpected buffer growth %v", stats)
		}
		t.Logf("growth %v", stats)
		return err
	})
}

// A failing size check precedes adoption. A panic after a successful
// replacement must instead unwind the new owner.
func TestRecordBufferMethodUnwindLedger(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Buffer struct { data []byte }
func (b *Buffer) Resize(n int) { b.data = make([]byte, n) }
func run(n int) (length int) {
	defer func() { if recover() != nil { length = -1 } }()
	var b Buffer
	b.Resize(131073)
	b.Resize(n)
	if n == 131075 { panic("stop") }
	return len(b.data)
}
func main() {
	for range 32 {
		if run(-1) != -1 || run(131074) != 131074 || run(131075) != -1 { return }
	}
	println("done")
}`)
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		stats, err := readLedger(in, "done\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != 160 || stats.released != 160 || stats.peakObjects != 2) {
			return fmt.Errorf("unexpected buffer replacement %v", stats)
		}
		t.Logf("replacement %v", stats)
		return err
	})
}

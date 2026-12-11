// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func trailer(arity int, mask []byte) string {
	data := append([]byte(summaryMagic), summaryVersion)
	data = binary.AppendUvarint(data, uint64(arity))
	return string(append(data, mask...))
}

func TestSummary(t *testing.T) {
	for _, arity := range []int{1, 7, 8, 9, 16, 17, 127, 128, 129} {
		mask := make([]byte, (arity+7)/8)
		mask[0] = 1
		mask[(arity-1)/8] |= 1 << ((arity - 1) % 8)
		wire := trailer(arity, mask)
		bits, err := readSummary(strings.NewReader(wire), arity)
		if err != nil || !bytes.Equal(bits, mask) || !readsParam(bits, 0) || !readsParam(bits, arity-1) || readsParam(bits, arity) {
			t.Errorf("arity %d: got %x, %v", arity, bits, err)
		}
		for i := range len(wire) {
			got, err := readSummary(strings.NewReader(wire[:i]), arity)
			if got != nil || i >= len(summaryMagic) && err == nil {
				t.Errorf("arity %d truncated to %d: got %x, %v", arity, i, got, err)
			}
		}
	}
	for _, wire := range []string{
		trailer(0, nil), trailer(1, nil), trailer(1, []byte{0}),
		trailer(2, []byte{1}), trailer(1, []byte{2}), trailer(1, []byte{1, 0}),
		summaryMagic + "\x01\x81\x00\x01", summaryMagic + "\x01" + strings.Repeat("\xff", 10),
	} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err == nil {
			t.Errorf("invalid %x: got %x, %v", wire, got, err)
		}
	}
	for _, wire := range []string{"", "other", summaryMagic + "\x02\x01\xff"} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err != nil {
			t.Errorf("unknown %x: got %x, %v", wire, got, err)
		}
	}
}

func FuzzReadSummary(f *testing.F) {
	f.Add(uint16(1), trailer(1, []byte{1}))
	f.Add(uint16(8), trailer(8, []byte{0xff}))
	f.Add(uint16(9), trailer(9, []byte{0, 1}))
	f.Add(uint16(0), summaryMagic)
	f.Fuzz(func(t *testing.T, count uint16, data string) {
		bits, err := readSummary(strings.NewReader(data), int(count))
		if bits != nil && (err != nil || len(bits) != (int(count)+7)/8 || trailer(int(count), bits) != data) {
			t.Fatalf("noncanonical result for %d formals: %x, %v", count, bits, err)
		}
	})
}

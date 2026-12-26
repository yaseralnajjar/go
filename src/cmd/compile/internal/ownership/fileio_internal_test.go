// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"cmd/internal/src"
)

func TestTargetErrnos(t *testing.T) {
	names := map[int]string{1: "a", 9: "bad descriptor", maxErrno: "last"}
	data := ExportErrnos(names)
	if got := ImportErrnos(bytes.NewReader(data)); !maps.Equal(got, names) {
		t.Fatalf("decoded %v, want %v", got, names)
	}
	reject := func(b []byte) {
		t.Helper()
		if ImportErrnos(bytes.NewReader(b)) != nil {
			t.Fatalf("accepted %x", b)
		}
	}
	for n := range len(data) {
		reject(data[:n])
	}
	reject(append(slices.Clone(data), 0))
	for _, tc := range []struct {
		offset int
		value  uint16
	}{
		{0, 0}, {4, 0}, {4, 2}, {4, 4}, {6, 0}, {8, 0}, {11, 1}, {11, maxErrno + 1}, {13, 65535},
	} {
		b := slices.Clone(data)
		binary.LittleEndian.PutUint16(b[tc.offset:], tc.value)
		reject(b)
	}
}

func TestDescriptorPackages(t *testing.T) {
	for _, op := range objabi.OwnershipFDs {
		for _, path := range []string{"internal/poll", "syscall", "example.org/mirror"} {
			if DescriptorOperation(path, op.Name) != (path == op.Package()) {
				t.Errorf("incorrect binding for %s.%s", path, op.Name)
			}
		}
	}
}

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

// A proof belongs to the exact operation and operands. In particular,
// a replacement of just the option value can change the kernel layout.
func TestDescriptorControls(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("syscall", "syscall")
	sig := types.NewSignature(nil, nil, nil)
	control := ir.NewFunc(pos, pos, pkg.Lookup("fcntl"), sig)
	wait := ir.NewFunc(pos, pos, pkg.Lookup("Select"), sig)
	set := ir.NewFunc(pos, pos, pkg.Lookup("SetsockoptTimeval"), sig)
	fact := ir.OwnershipSummary{ErrorResult: true}
	for _, tc := range []struct {
		fn       *ir.Func
		args     ir.Nodes
		controls []int
	}{
		{control, ir.Nodes{indexInt(4), indexInt(3), indexInt(0)}, []int{1}},
		{wait, ir.Nodes{indexInt(64), nil, nil, nil, nil}, []int{0}},
		{set, ir.Nodes{indexInt(4), indexInt(1), indexInt(20), nil}, []int{1, 2}},
	} {
		proof := contractProof{target: tc.fn}
		for _, i := range tc.controls {
			proof.controls = append(proof.controls, tc.args[i])
		}
		if !proof.matches(tc.fn, fact, tc.args) || proof.matches(tc.fn, ir.OwnershipSummary{}, tc.args) {
			t.Fatalf("missing proof or result check for %v", tc.fn)
		}
		for _, i := range tc.controls {
			args := slices.Clone(tc.args)
			args[i] = indexInt(2048)
			if proof.matches(tc.fn, fact, args) || proof.matches(tc.fn, fact, args[:i]) {
				t.Fatalf("accepted replaced or removed argument %d of %v", i, tc.fn)
			}
		}
		proof.controls = nil
		if proof.matches(tc.fn, fact, tc.args) {
			t.Fatalf("accepted missing control operands for %v", tc.fn)
		}
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

import (
	"testing"

	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestAssignmentWrites(t *testing.T) {
	pos := src.NoXPos
	name := func(s string, c Class) *Name {
		n := NewNameAt(pos, &types.Sym{Name: s}, nil)
		n.Class = c
		return n
	}
	x, y := name("x", PAUTO), name("y", PPARAM)
	shared := name("shared", PAUTO)
	shared.SetAddrtaken(true)
	global := name("global", PEXTERN)
	result := name("r", PPARAMOUT)
	blank := name("_", PEXTERN)
	div := NewBinaryExpr(pos, ODIV, x, y)
	index := NewIndexExpr(pos, x, y)
	for _, tc := range []struct {
		name      string
		dst       *Name
		deferSeen bool
		operand   Node
		save      bool
	}{
		{"independent", x, false, y, false},
		{"same", x, false, x, true},
		{"divisor", y, false, div, true},
		{"subscript", y, false, index, true},
		{"array", x, false, index, true},
		{"indirect read", nil, false, index, true},
		{"local arithmetic", nil, false, div, false},
		{"address taken", nil, false, shared, true},
		{"possible alias", shared, false, global, true},
		{"blank", blank, true, global, false},
		{"ordinary result", result, false, div, false},
		{"visible result", result, true, div, true},
		{"local with defer", x, true, y, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes AssignmentWrites
			writes.Record(tc.dst, tc.deferSeen)
			if got := Any(tc.operand, writes.Affects); got != tc.save {
				t.Errorf("save = %v, want %v", got, tc.save)
			}
		})
	}
}

func TestAssignmentCaptureStorage(t *testing.T) {
	x := NewNameAt(src.NoXPos, &types.Sym{Name: "x"}, nil)
	x.Class = PAUTO
	for _, shared := range []bool{false, true} {
		x.SetAddrtaken(!shared)
		var writes AssignmentWrites
		writes.RecordLocal(x, shared)
		if !writes.AffectsLocal(x, shared) || writes.Affects(NewIndexExpr(src.NoXPos, x, x)) != shared {
			t.Errorf("incorrect capture write with shared=%v", shared)
		}
		var indirect AssignmentWrites
		indirect.Record(nil, false)
		if indirect.AffectsLocal(x, shared) != shared {
			t.Errorf("incorrect capture read with shared=%v", shared)
		}
	}
}

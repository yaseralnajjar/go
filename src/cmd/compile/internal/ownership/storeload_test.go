// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/internal/src"
)

// Evaluate all 16 occupancy patterns at once. Each bit of truth records
// the concrete outcome in one pattern. A proof may forget a fact at a
// join but must never authorize a load from an absent slot.
func FuzzGuardedLoads(f *testing.F) {
	f.Add(byte(0), []byte{0, 1, 8, 6, 9, 10})
	f.Add(byte(1), []byte{3, 7, 9, 10})
	f.Add(byte(4), []byte{7, 4, 8, 3, 1, 9, 8})
	f.Fuzz(func(t *testing.T, initial byte, code []byte) {
		if len(code) == 0 || len(code) > 64 {
			return
		}
		slots := [...]int64{0, 1, 31, 63}
		patterns := [...]uint16{0xaaaa, 0xcccc, 0xf0f0, 0xff00}
		pos := src.NoXPos
		p := indexedStore{nilTests: make(map[ir.Node]int64)}
		type expr struct {
			tree  ir.Node
			truth uint16
		}
		var stack []expr
		for _, op := range code {
			op %= 11
			n := len(stack)
			switch {
			case op == 10 && n >= 1:
				x := &stack[n-1]
				x.tree = ir.NewUnaryExpr(pos, ir.ONOT, x.tree)
				x.truth = ^x.truth
			case op >= 8 && n >= 2:
				x, y := &stack[n-2], stack[n-1]
				stack = stack[:n-1]
				if op == 8 {
					x.tree = ir.NewLogicalExpr(pos, ir.OANDAND, x.tree, y.tree)
					x.truth &= y.truth
				} else {
					x.tree = ir.NewLogicalExpr(pos, ir.OOROR, x.tree, y.tree)
					x.truth |= y.truth
				}
			default:
				i := op % 4
				test, truth := ir.ONE, patterns[i]
				if op >= 4 {
					test, truth = ir.OEQ, ^truth
				}
				leaf := ir.NewBinaryExpr(pos, test, nil, nil)
				p.nilTests[leaf] = slots[i]
				stack = append(stack, expr{leaf, truth})
			}
		}
		var incoming uint64
		worlds := ^uint16(0)
		for i, slot := range slots {
			if initial&(1<<i) != 0 {
				incoming |= 1 << slot
				worlds &= patterns[i]
			}
		}
		for _, x := range stack {
			yes, no := p.guardedLoads(x.tree, nil, incoming)
			for i, slot := range slots {
				absent := worlds &^ patterns[i]
				if yes&(1<<slot) != 0 && absent&x.truth != 0 || no&(1<<slot) != 0 && absent&^x.truth != 0 {
					t.Fatalf("slot %d absent in %#x, outcomes %#x, inferred %#x/%#x", slot, absent, x.truth, yes, no)
				}
			}
		}
	})
}

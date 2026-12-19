// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Interpret each accepted guard with a false status. The expression must
// neither inspect the payload nor take the edge that grants access to it.
// Generate both operand orders and nested mixtures of &&, || and !.
func FuzzStatusGuard(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.guard", "guard")
	status := ir.NewNameAt(pos, pkg.Lookup("ok"), types.Types[types.TBOOL])
	read := ir.NewNameAt(pos, pkg.Lookup("read"), types.Types[types.TBOOL])
	for _, seed := range [][]byte{{}, {0}, {0, 0}, {4, 1}, {4, 1, 1}, {0, 1}, {1, 0}, {2}, {5, 0}, {0, 5}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 32 {
			return
		}
		var test ir.Node = status
		for _, b := range input {
			switch b % 6 {
			case 0:
				test = ir.NewLogicalExpr(pos, ir.OANDAND, test, read)
			case 1:
				test = ir.NewLogicalExpr(pos, ir.OOROR, test, read)
			case 2:
				test = ir.NewLogicalExpr(pos, ir.OANDAND, read, test)
			case 3:
				test = ir.NewLogicalExpr(pos, ir.OOROR, read, test)
			case 4:
				test = ir.NewUnaryExpr(pos, ir.ONOT, test)
			case 5:
				if test != status {
					test.(ir.InitNode).SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
				}
			}
		}
		_, inverted, ok := presenceGuard(test, status)
		if !ok {
			return
		}
		var eval func(ir.Node) bool
		eval = func(n ir.Node) bool {
			if len(n.Init()) != 0 || n == read {
				t.Fatalf("unguarded operation after failure, input %x", input)
			}
			switch n.Op() {
			case ir.ONAME:
				return false
			case ir.ONOT:
				return !eval(n.(*ir.UnaryExpr).X)
			case ir.OANDAND:
				x := n.(*ir.LogicalExpr)
				return eval(x.X) && eval(x.Y)
			case ir.OOROR:
				x := n.(*ir.LogicalExpr)
				return eval(x.X) || eval(x.Y)
			}
			panic("unknown test operation")
		}
		if eval(test) != inverted {
			t.Fatalf("failure takes successful edge, input %x", input)
		}
	})
}

// The absence of an entry supplies either nil or false. Compare every
// intermediate result with a direct evaluation on that input. Once an
// operand would execute on failure, no enclosing test can undo it.
func FuzzPresenceGuard(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.presence", "presence")
	status := ir.NewNameAt(pos, pkg.Lookup("ok"), types.Types[types.TBOOL])
	ptr := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(types.Types[types.TINT]))
	f.Add(byte(0), []byte{0, 2, 1, 2, 0})
	f.Add(byte(3), []byte{1, 2, 0})
	f.Add(byte(6), []byte{0, 1})
	f.Add(byte(15), []byte{1, 3})
	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		subject, other, match := status, ir.NewBool(pos, mode&8 != 0), mode&8 == 0
		if mode&1 != 0 {
			subject, other, match = ptr, ir.NewNilExpr(pos, ptr.Type()), true
		}
		var left, right ir.Node = subject, other
		if mode&2 != 0 {
			left, right = right, left
		}
		op := ir.OEQ
		if mode&4 != 0 {
			op = ir.ONE
			match = !match
		}
		var test ir.Node = ir.NewBinaryExpr(pos, op, left, right)
		var want ir.Nodes
		safe := true
		for _, b := range data[:min(len(data), 40)] {
			if b%4 == 2 {
				test = ir.NewUnaryExpr(pos, ir.ONOT, test)
				match = !match
				continue
			}
			read := ir.NewNameAt(pos, pkg.Lookup("read"), status.Type())
			want.Append(read)
			if b%4 == 3 {
				test = ir.NewLogicalExpr(pos, ir.OANDAND, read, test)
				safe = false
			} else if b%4 == 0 {
				test = ir.NewLogicalExpr(pos, ir.OANDAND, test, read)
				if match {
					safe = false
				}
			} else {
				test = ir.NewLogicalExpr(pos, ir.OOROR, test, read)
				if !match {
					safe = false
				}
			}
		}
		got, failure, ok := presenceGuard(test, subject)
		if ok != safe || ok && (failure != match || !slices.Equal(got, want)) {
			t.Fatalf("mode %d input %x: accepted %t, failure %t, terms %d; want %t, %t, %d", mode, data, ok, failure, len(got), safe, match, len(want))
		}
	})
}

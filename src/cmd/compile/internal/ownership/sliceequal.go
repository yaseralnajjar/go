// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// lowerSliceEqual recognizes a length check followed by a complete,
// side-effect-free equality loop. Only integers and booleans have the
// required bitwise equality here. Keep the original length check so a
// short operand can never be read past its end.
func lowerSliceEqual(fn *ir.Func) {
	if len(fn.Body) != 3 || fn.OClosure != nil || fn.Type().NumResults() != 1 || fn.Type().Result(0).Type != types.Types[types.TBOOL] {
		return
	}
	loop, ok := fn.Body[1].(*ir.RangeStmt)
	if !ok || !loop.Def || loop.Value != nil || len(loop.Body) != 1 || loop.Label != nil || loop.Prealloc != nil {
		return
	}
	i, ok := loop.Key.(*ir.Name)
	if !ok || i.Defn != loop || i.Addrtaken() || i.Curfn != fn || !i.Type().IsKind(types.TINT) {
		return
	}
	for _, init := range loop.Init() {
		if decl, ok := init.(*ir.Decl); !ok || decl.X != i || len(decl.Init()) != 0 {
			return
		}
	}
	returns := func(n ir.Node, want bool) bool {
		r := singleReturn(n)
		return r != nil && ir.IsConst(r, constant.Bool) && ir.BoolVal(r) == want
	}
	mismatch := func(n ir.Node) *ir.BinaryExpr {
		b, ok := n.(*ir.IfStmt)
		if !ok || len(b.Init()) != 0 || len(b.Else) != 0 || len(b.Body) != 1 || !returns(b.Body[0], false) {
			return nil
		}
		test, ok := b.Cond.(*ir.BinaryExpr)
		if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 {
			return nil
		}
		return test
	}
	lengths := mismatch(fn.Body[0])
	values := mismatch(loop.Body[0])
	if lengths == nil || values == nil || !returns(fn.Body[2], true) {
		return
	}
	operand := func(length, index ir.Node) *ir.Name {
		n, ok := length.(*ir.UnaryExpr)
		if !ok || n.Op() != ir.OLEN || len(n.Init()) != 0 {
			return nil
		}
		p, ok := n.X.(*ir.Name)
		if !ok || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || !view(p.Type()) || !wordScalar(p.Type().Elem()) {
			return nil
		}
		v, ok := index.(*ir.IndexExpr)
		if !ok || v.Op() != ir.OINDEX || len(v.Init()) != 0 || v.X != p || v.Index != i || !v.Bounded() {
			return nil
		}
		return p
	}
	x, y := operand(lengths.X, values.X), operand(lengths.Y, values.Y)
	if x == nil || y == nil || loop.X != x || !types.Identical(x.Type(), y.Type()) {
		return
	}
	ir.WithFunc(fn, func() {
		pos := loop.Pos()
		ptr := func(p *ir.Name) ir.Node {
			return typecheck.ConvNop(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OSPTR, p)), types.Types[types.TUNSAFEPTR])
		}
		count := typecheck.Conv(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, x)), types.Types[types.TUINTPTR])
		bytes := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OMUL, count, ir.NewUintptr(pos, x.Type().Elem().Size())))
		equal := typecheck.Call(pos, typecheck.LookupRuntime("memequal"), ir.Nodes{ptr(x), ptr(y), bytes}, false)
		ret := fn.Body[2].(*ir.ReturnStmt)
		ret.Results[0] = equal
		fn.Body = ir.Nodes{fn.Body[0], ret}
		if base.Flag.LowerM > 1 {
			base.WarnfAt(pos, "ownership: bulk slice equality in %v", fn)
		}
	})
}

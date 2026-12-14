// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

const (
	littleEndian = 1
	bigEndian    = 2
)

// A word reader is a pure function of the first width bytes. Only this
// operation, never the unchecked original body, may replace a checked call.
func wordSignature(fn *ir.Func, width uint64) bool {
	sig := fn.Type()
	if sig.NumParams() != 1 || sig.NumResults() != 1 || sig.IsVariadic() || sig.HasShape() {
		return false
	}
	if recv := sig.Recv(); recv != nil && (!recv.Type.IsStruct() || recv.Type.NumFields() != 0) {
		return false
	}
	t := sig.Param(0).Type
	if !t.IsSlice() || t.Sym() != nil || !types.Identical(t.Elem(), types.Types[types.TUINT8]) {
		return false
	}
	r := sig.Result(0).Type
	return width == 2 && r == types.Types[types.TUINT16] ||
		width == 4 && r == types.Types[types.TUINT32] ||
		width == 8 && r == types.Types[types.TUINT64]
}

// The first statement was already matched as _ = b[width-1]. Match
// the return expression from right to left, requiring exactly one term
// per output byte. The first high shift distinguishes the byte orders.
func wordOrder(fn *ir.Func, width uint64) uint8 {
	if len(fn.Body) != 2 || fn.Pragma != 0 || fn.Sym().Linkname != "" || !wordSignature(fn, width) {
		return 0
	}
	ret, ok := fn.Body[1].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return 0
	}
	return wordTerms(ret.Results[0], fn.Type().Param(0).Nname, fn.Type().Result(0).Type, int64(width))
}

func wordTerms(x ir.Node, param types.Object, result *types.Type, width int64) uint8 {
	var order uint8
	for i := width - 1; i >= 0; i-- {
		term := x
		if i != 0 {
			or, ok := x.(*ir.BinaryExpr)
			if !ok || or.Op() != ir.OOR || len(or.Init()) != 0 {
				return 0
			}
			shift, ok := or.Y.(*ir.BinaryExpr)
			if !ok || shift.Op() != ir.OLSH || len(shift.Init()) != 0 || len(shift.Y.Init()) != 0 || bound(shift.Y, -1) != 8*i {
				return 0
			}
			x, term = or.X, shift.X
		}
		conv, ok := term.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONV || len(conv.Init()) != 0 || conv.Type() != result {
			return 0
		}
		idx, ok := conv.X.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || len(idx.Index.Init()) != 0 || idx.X != param {
			return 0
		}
		j := bound(idx.Index, -1)
		switch {
		case j == i && order != bigEndian:
			order = littleEndian
		case j == width-1-i && order != littleEndian:
			order = bigEndian
		default:
			return 0
		}
	}
	return order
}

// Only the slice argument will be evaluated by the replacement.
func wordCall(call *ir.CallExpr, fn *ir.Func) bool {
	if call.NoInline || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.KeepAlive) != 0 || len(call.Fun.Init()) != 0 {
		return false
	}
	if fn.Type().Recv() == nil {
		return len(call.Args) == 1 && call.Fun == fn.Nname
	}
	return len(call.Args) == 2 && call.Fun.Op() == ir.OMETHEXPR && emptyReceiver(call.Args[0])
}

// Keep the evaluation point precise: only replace a whole right-hand
// side or a sole return value after the call and all effects were checked.
func (calls contractCalls) expandWords(pkg *ir.Package) {
	if len(calls) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			ir.VisitList(fn.Body, func(n ir.Node) {
				rhs := valueOperand(n)
				if as, ok := n.(*ir.AssignOpStmt); ok && as.X.Op() == ir.ONAME {
					rhs = &as.Y
				}
				if rhs == nil {
					return
				}
				call, ok := (*rhs).(*ir.CallExpr)
				if !ok {
					return
				}
				proof, ok := calls[call]
				if !ok {
					return
				}
				fact := pkg.OwnershipSummaries[proof.target]
				if fact.WordOrder != 0 && validPrefix(proof.target, fact) && wordCall(call, proof.target) {
					*rhs = readWord(fn, call, proof.argument, fact)
				}
			})
		})
	}
}

// Evaluate the argument once and preserve the entry guard. Express the
// load as normal typed operations for the SSA backend to combine where
// unaligned accesses are supported.
func readWord(fn *ir.Func, call *ir.CallExpr, arg ir.Node, fact ir.OwnershipSummary) ir.Node {
	pos := call.Pos()
	b := typecheck.TempAt(pos, fn, arg.Type())
	init := ir.Nodes{typecheck.Stmt(ir.NewAssignStmt(pos, b, arg)), guardPrefix(pos, b, fact.MinLength)}
	var word ir.Node
	for i := int64(0); i < int64(fact.MinLength); i++ {
		j := i
		if fact.WordOrder == bigEndian {
			j = int64(fact.MinLength) - 1 - i
		}
		idx := ir.NewIndexExpr(pos, b, ir.NewInt(pos, j))
		idx.SetBounded(true)
		term := typecheck.Conv(typecheck.Expr(idx), call.Type())
		if i == 0 {
			word = term
			continue
		}
		shift := ir.NewBinaryExpr(pos, ir.OLSH, term, ir.NewInt(pos, 8*i))
		word = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OOR, word, shift))
	}
	return ir.InitExpr(init, word)
}

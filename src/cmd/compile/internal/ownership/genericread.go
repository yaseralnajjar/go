// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A generic instantiation can be shared with callers in another
// package. Specialize the checked load at the call, never the shared
// function. An unproved use retains all of its ordinary bounds checks.
type genericRead struct {
	target *ir.Func
	source ir.Node
	order  uint8
}

func genericWord(fn *ir.Func) uint8 {
	sig := fn.Type()
	if !sig.HasShape() || sig.Recv() != nil || sig.NumParams() != 2 || sig.NumResults() != 1 || sig.IsVariadic() ||
		sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName || fn.OClosure != nil ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Nosplit != 0 || fn.Wrapper() {
		return 0
	}
	t := sig.Param(1).Type
	if !t.IsString() && (!t.IsSlice() || !types.Identical(t.Elem(), types.Types[types.TUINT8])) {
		return 0
	}
	body := fn.Body
	if len(body) == 2 {
		// An architecture constant may select a shorter word elsewhere.
		test, ok := body[0].(*ir.IfStmt)
		if !ok || len(test.Init()) != 0 || len(test.Else) != 0 || len(test.Cond.Init()) != 0 || test.Cond.Op() != ir.OLITERAL || ir.BoolVal(test.Cond) {
			return 0
		}
		body = body[1:]
	}
	if len(body) != 1 {
		return 0
	}
	ret, ok := body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return 0
	}
	x := ret.Results[0]
	if sig.Result(0).Type == types.Types[types.TUINTPTR] {
		conv, ok := x.(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONVNOP || len(conv.Init()) != 0 || conv.Type() != sig.Result(0).Type {
			return 0
		}
		x = conv.X
	}
	if x.Type() != types.Types[types.TUINT64] || sig.Result(0).Type != types.Types[types.TUINT64] && sig.Result(0).Type != types.Types[types.TUINTPTR] {
		return 0
	}
	return wordTerms(x, sig.Param(1).Nname, x.Type(), 8)
}

func (c *checker) recordGenericRead(call *ir.CallExpr, fn *ir.Func) {
	if len(call.Args) != 2 || call.GoDefer || call.IsDDD || call.NoInline || len(call.Init()) != 0 || len(call.KeepAlive) != 0 || call.Fun != fn.Nname || call.DeferAt != nil || call.RType != nil {
		return
	}
	order := genericWord(fn)
	if order == 0 {
		return
	}
	if _, ok := call.Args[0].(*ir.AddrExpr); !ok {
		return
	}
	arg := call.Args[1]
	if len(arg.Init()) != 0 || c.minimumLength(arg) < 8 {
		return
	}
	if c.effects.words == nil {
		c.effects.words = make(map[*ir.CallExpr]genericRead)
	}
	c.effects.words[call] = genericRead{fn, arg, order}
}

func (e *effects) expandGenericReads(fn *ir.Func) {
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildren(n, edit)
		// Keep the load at its exact evaluation point, including under
		// short-circuit operators. The temporary holds a value, not a
		// reference to memory that a later operand could change.
		if op, ok := n.(*ir.BinaryExpr); ok {
			for _, operand := range []*ir.Node{&op.X, &op.Y} {
				call, ok := (*operand).(*ir.CallExpr)
				if !ok {
					continue
				}
				proof, ok := e.words[call]
				if !ok || directTarget(call) != proof.target || len(call.Args) != 2 || call.Args[1] != proof.source || genericWord(proof.target) != proof.order {
					continue
				}
				fact := ir.OwnershipSummary{MinLength: 8, WordOrder: proof.order}
				value := readWord(fn, call, proof.source, fact)
				tmp := typecheck.TempAt(call.Pos(), fn, call.Type())
				save := typecheck.Stmt(ir.NewAssignStmt(call.Pos(), tmp, value))
				*operand = ir.InitExpr(ir.Nodes{save}, tmp)
			}
		}
		return n
	}
	for i, s := range fn.Body {
		fn.Body[i] = edit(s)
	}
}

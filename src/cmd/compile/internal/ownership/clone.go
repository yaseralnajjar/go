// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// A clone returns the same number of elements as its sole slice input.
// A generic instantiation has an additional dictionary argument. The
// checked body cannot inspect the dictionary or retain the input.
func cloneSignature(sig *types.Type) bool {
	if sig.Recv() != nil || sig.IsVariadic() || sig.NumResults() != 1 || sig.Result(0).Sym != nil {
		return false
	}
	i := 0
	if sig.HasShape() {
		if sig.NumParams() != 2 || sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName {
			return false
		}
		i++
	}
	t := sig.Result(0).Type
	return sig.NumParams() == i+1 && view(t) && appendElement(t.Elem()) && types.Identical(t, sig.Param(i).Type)
}

func cloneResult(fn *ir.Func) bool {
	return fn != nil && typecheck.Target.OwnershipSummaries[fn].Result == freshResult && cloneSignature(fn.Type())
}

// Preserve an optional nil guard in the original body. An unguarded
// append to an empty literal returns a non-nil slice even for nil input.
func cloneBody(fn *ir.Func) (*ir.Name, *ir.CallExpr) {
	if fn.OClosure != nil || fn.Wrapper() || fn.Sym().Linkname != "" || fn.Pragma&^(ir.Noinline|ir.Nosplit) != 0 ||
		!cloneSignature(fn.Type()) || len(fn.Body) < 1 || len(fn.Body) > 2 {
		return nil, nil
	}
	x, ok := fn.Type().Param(fn.Type().NumParams() - 1).Nname.(*ir.Name)
	if !ok || x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || ir.IsBlank(x) {
		return nil, nil
	}
	if len(fn.Body) == 2 {
		b, ok := fn.Body[0].(*ir.IfStmt)
		if !ok || len(b.Init()) != 0 || len(b.Body) != 1 || len(b.Else) != 0 || !ir.IsNil(singleReturn(b.Body[0])) {
			return nil, nil
		}
		test, ok := b.Cond.(*ir.BinaryExpr)
		if !ok || test.Op() != ir.OEQ || test.X != x || !ir.IsNil(test.Y) || len(test.Init()) != 0 || len(test.Y.Init()) != 0 {
			return nil, nil
		}
	}
	call, ok := singleReturn(fn.Body[len(fn.Body)-1]).(*ir.CallExpr)
	if !ok || call.GoDefer || call.DeferAt != nil || len(call.KeepAlive) != 0 || !types.Identical(call.Type(), x.Type()) {
		return nil, nil
	}
	return x, call
}

// Prove the body from its operations, independently of the package
// and function name. The only acquisition is append(S{}, src...).
func isClone(fn *ir.Func) bool {
	x, app := cloneBody(fn)
	if app == nil || app.Op() != ir.OAPPEND || !app.IsDDD || len(app.Args) != 2 || app.Args[1] != x {
		return false
	}
	return cloneBase(app.Args[0]) && types.Identical(app.Args[0].Type(), x.Type())
}

// Leave the append visible to escape analysis. Its second operand
// supplies only pointer-free values. Lower after rechecking the entire body.
func lowerClone(fn *ir.Func) bool {
	if !isClone(fn) {
		return false
	}
	x, app := cloneBody(fn)
	nilBase := nilSlice(app.Args[0])
	elem := x.Type().Elem()
	clone := typecheck.LookupRuntime("ownershipCloneSlice", elem, elem)
	call := typecheck.Call(app.Pos(), clone, ir.Nodes{x, ir.NewUintptr(app.Pos(), elem.Size()), ir.NewBool(app.Pos(), nilBase)}, false)
	call.SetType(x.Type())
	fn.Body[len(fn.Body)-1].(*ir.ReturnStmt).Results[0] = call
	return verifiedClone(fn, nilBase)
}

func verifiedClone(fn *ir.Func, nilBase bool) bool {
	x, call := cloneBody(fn)
	return call != nil && borrowRuntimeCall(call) == "ownershipCloneSlice" && !call.IsDDD && len(call.Args) == 3 && call.Args[0] == x &&
		len(call.Args[2].Init()) == 0 && ir.IsConst(call.Args[2], constant.Bool) && ir.BoolVal(call.Args[2]) == nilBase &&
		len(call.Args[1].Init()) == 0 && call.Args[1].Type().IsUintptr() && bound(call.Args[1], -1) == x.Type().Elem().Size()
}

func cloneCallee(call *ir.CallExpr) bool {
	fn := directTarget(call)
	if !cloneResult(fn) || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() || call.GoDefer || call.IsDDD {
		return false
	}
	src := call.Args[len(call.Args)-1]
	t := call.Type()
	return view(t) && types.Identical(src.Type(), t) && types.Identical(t.Elem(), fn.Type().Result(0).Type.Elem())
}

// cloneBase accepts only a nil slice or a fresh empty slice literal.
// Appending zero elements preserves the distinction between the two.
func cloneBase(x ir.Node) bool {
	if len(x.Init()) != 0 || !view(x.Type()) || !appendElement(x.Type().Elem()) {
		return false
	}
	if lit, ok := x.(*ir.CompLitExpr); ok {
		return lit.Op() == ir.OSLICELIT && lit.Len == 0 && len(lit.List) == 0 && lit.Prealloc == nil
	}
	return nilSlice(x)
}

// Split a local clone into a fresh declaration and a copy or self-append
// before lifetime inference. The new binding is invisible in its own
// source initializer. No user expression changes order.
func lowerLocalClones(fn *ir.Func, privateCaps map[*ir.Name]bool, converted *ir.NameSet) {
	expand := func(list ir.Nodes) ir.Nodes {
		var result ir.Nodes
		start := 0
		for i, stmt := range list {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || !as.Def {
				continue
			}
			x, local := as.X.(*ir.Name)
			if !local || x.Curfn != fn || x.Defn != as || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || as.Y == nil || len(as.Y.Init()) != 0 || !types.Identical(x.Type(), as.Y.Type()) {
				continue
			}
			var fill ir.Node
			switch rhs := as.Y.(type) {
			case *ir.ConvExpr:
				// A plain name or literal can supply both the length and the
				// source without repeating any user expression.
				if rhs.Op() != ir.OSTR2BYTES || len(rhs.X.Init()) != 0 || rhs.X.Op() != ir.ONAME && !ir.IsConst(rhs.X, constant.String) {
					continue
				}
				pos := as.Pos()
				var length ir.Node
				if ir.IsConst(rhs.X, constant.String) {
					length = ir.NewBasicLit(pos, types.Types[types.TINT], constant.MakeInt64(int64(len(ir.StringVal(rhs.X)))))
				} else {
					length = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, rhs.X))
				}
				mk := ir.NewMakeExpr(pos, ir.OMAKESLICE, length, nil)
				mk.SetType(x.Type())
				mk.SetTypecheck(1)
				as.Y = mk
				fill = ir.NewBinaryExpr(pos, ir.OCOPY, x, rhs.X)
				// The original conversion may have spare capacity.
				// Even the initial header has a private capacity.
				privateCaps[x] = true
				converted.Add(x)
			case *ir.CallExpr:
				if rhs.Op() != ir.OAPPEND || !rhs.IsDDD || len(rhs.Args) != 2 || !types.Identical(rhs.Args[0].Type(), x.Type()) {
					continue
				}
				if !cloneBase(rhs.Args[0]) {
					continue
				}
				as.Y = rhs.Args[0]
				if nilSlice(as.Y) {
					as.Y = ir.NewNilExpr(as.Pos(), x.Type())
				}
				rhs.Args[0] = x
				fill = ir.NewAssignStmt(as.Pos(), x, rhs)
			default:
				continue
			}
			result = append(result, list[start:i+1]...)
			result = append(result, typecheck.Stmt(fill))
			start = i + 1
		}
		if result == nil {
			return list
		}
		return append(result, list[start:]...)
	}
	ir.Visit(fn, func(n ir.Node) {
		// A byte conversion consumed by copy or spread append has
		// no observable slice header. Expose the original operand to
		// lifetime and panic analysis before either records its uses.
		switch v := n.(type) {
		case *ir.BinaryExpr:
			if v.Op() == ir.OCOPY {
				v.Y = bulkOperand(v.Y)
			}
		case *ir.CallExpr:
			if v.Op() == ir.OAPPEND && v.IsDDD && len(v.Args) == 2 {
				v.Args[1] = appendOperand(fn, v.Args[0], bulkOperand(v.Args[1]))
			}
		}
		statementLists(n, func(body *ir.Nodes) { *body = expand(*body) })
	})
}

// The string forms of both operations read the same bytes once,
// including when the destination has length zero. No loan of the
// source can escape in the result.
func bulkOperand(src ir.Node) ir.Node {
	if conv, ok := src.(*ir.ConvExpr); ok && byteConversion(conv) {
		return conv.X
	}
	return src
}

// In dst = append(dst, string(src)...), the snapshot cannot be observed
// separately. A local destination has no evaluation effects. Spread
// append reads the source before replacing the destination, including
// when their arrays overlap. A saved string still needs its own storage.
func appendOperand(fn *ir.Func, dst, src ir.Node) ir.Node {
	conv, ok := src.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OBYTES2STR || !bareConversion(conv) {
		return src
	}
	x, ok := dst.(*ir.Name)
	if !ok || x.Curfn != fn || x.Class != ir.PAUTO || x.Addrtaken() || x.IsClosureVar() {
		return src
	}
	if v, ok := byteViewSource(conv); ok && v.Base.Curfn == fn && !v.Base.Addrtaken() {
		return v.Source
	}
	return src
}

// A string converted to []byte at a multi-argument call has distinct
// storage. Siblings may observe aliasing or write the bytes, so give
// each conversion its own local and use the ordinary clone and release
// checks. Only the scalar result may leave this temporary scope.
func bindByteArguments(fn *ir.Func) {
	temps := temporaryOwners{fn: fn}
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		slot := testOperand(stmt)
		if slot == nil {
			return nil
		}
		call, ok := entryExpression(stmt, slot).(*ir.CallExpr)
		if !ok || len(call.Args) < 2 || call.Op() != ir.OCALLFUNC || !eagerArguments(call) {
			return nil
		}
		var steps []operandStep
		for i, arg := range call.Args {
			if conv, ok := arg.(*ir.ConvExpr); ok && byteConversion(conv) && (conv.X.Op() == ir.ONAME || conv.X.Op() == ir.OLITERAL) {
				steps = append(steps, operandStep{slot: &call.Args[i], owner: conv})
				continue
			}
			if len(arg.Init()) != 0 || arg.Op() != ir.ONAME && arg.Op() != ir.OLITERAL {
				return nil
			}
		}
		if len(steps) == 0 {
			return nil
		}
		body := temps.emit(steps)
		body.Append(temps.save(slot))
		return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(stmt.Pos(), body)), stmt}
	})
}

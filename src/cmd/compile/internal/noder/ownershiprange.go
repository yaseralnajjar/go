// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import (
	"cmd/compile/internal/syntax"
	"cmd/compile/internal/types2"
)

// A synchronous iterator can forward the values of a range unchanged:
//
//	func(yield func(int, T) bool) {
//	    for i, v := range xs {
//	        if !yield(i, v) { return }
//	    }
//	}
//
// There is no work before, between or after calls. In particular, the
// iterator cannot save yield, intercept a panic, or resume after break.
// Use the underlying range before rangefunc introduces a closure and
// deferprocat. The caller's branches and defers stay in their own frame.
// Ordinary ownership, iteration bounds and cleanup checks still apply.
func (pw *pkgWriter) lowerForwardingRanges(files []*syntax.File) {
	// Discover candidates before rewriting any use. Otherwise the result
	// for a chain of iterators could depend on declaration order.
	var named map[*types2.Func]*syntax.RangeClause
	for obj, fn := range pw.funDecls {
		if fn.Recv != nil || fn.Pragma != nil || len(fn.TParamList) != 0 || fn.Body == nil {
			continue
		}
		if src := forwardedRange(pw.info, fn.Type, fn.Body); src != nil {
			if named == nil {
				named = make(map[*types2.Func]*syntax.RangeClause)
			}
			named[obj] = src
		}
	}
	for _, file := range files {
		syntax.Inspect(file, func(n syntax.Node) bool {
			loop, ok := n.(*syntax.ForStmt)
			if !ok {
				return true
			}
			dst, ok := loop.Init.(*syntax.RangeClause)
			if !ok || dst.Lhs != nil && !dst.Def {
				return true
			}
			var src *syntax.RangeClause
			switch x := syntax.Unparen(dst.X).(type) {
			case *syntax.FuncLit:
				src = forwardedRange(pw.info, x.Type, x.Body)
			case *syntax.Name:
				obj, _ := pw.info.Uses[x].(*types2.Func)
				src = named[obj]
			}
			if src != nil && !callsRecover(pw.info, loop.Body) {
				bindForwardedRange(dst, src)
			}
			return true
		})
	}
}

// A recover in the loop body is called from the implicit yield closure.
// Moving it into a deferred caller would make the call direct.
func callsRecover(info *types2.Info, body *syntax.BlockStmt) bool {
	builtin := types2.Universe.Lookup("recover")
	found := false
	syntax.Inspect(body, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.FuncLit:
			return false // a separate frame either way
		case *syntax.Name:
			found = found || info.Uses[x] == builtin
		}
		return !found
	})
	return found
}

// forwardedRange recognizes one direct loop whose only effect is a
// single call to the iterator parameter followed by an immediate stop
// on false. Match the forwarded bindings by identity, without conversion.
func forwardedRange(info *types2.Info, typ *syntax.FuncType, body *syntax.BlockStmt) *syntax.RangeClause {
	if len(typ.ParamList) != 1 || len(typ.ResultList) != 0 || len(body.List) != 1 {
		return nil
	}
	yield, ok := info.Defs[typ.ParamList[0].Name].(*types2.Var)
	if !ok {
		return nil
	}
	sig, ok := types2.CoreType(yield.Type()).(*types2.Signature)
	if !ok || sig.Variadic() {
		return nil
	}
	loop, ok := body.List[0].(*syntax.ForStmt)
	if !ok || len(loop.Body.List) != 1 {
		return nil
	}
	src, ok := loop.Init.(*syntax.RangeClause)
	if !ok || src.Lhs != nil && !src.Def {
		return nil
	}
	// Preserve a single evaluation. Moving a call across the frame
	// boundary could change what recover observes.
	switch syntax.Unparen(src.X).(type) {
	case *syntax.Name, *syntax.BasicLit:
	default:
		return nil
	}
	// With a pointer to an array, discarding the last variable can
	// suppress a dereference (and a nil pointer panic). Do not change
	// the evaluation of such a loop or introduce another iterator call.
	switch types2.CoreType(src.X.GetTypeInfo().Type).(type) {
	case *types2.Signature, *types2.Pointer, nil:
		return nil
	}

	call := yieldCall(info, loop, yield)
	if call == nil || len(call.ArgList) != sig.Params().Len() {
		return nil
	}

	i := 0
	for _, inner := range syntax.UnpackListExpr(src.Lhs) {
		name, ok := inner.(*syntax.Name)
		if !ok {
			return nil
		}
		if name.Value == "_" {
			continue
		}
		if i == len(call.ArgList) {
			return nil
		}
		arg, ok := syntax.Unparen(call.ArgList[i]).(*syntax.Name)
		v, declared := info.Defs[name].(*types2.Var)
		if !ok || !declared || info.Uses[arg] != v || !types2.Identical(v.Type(), sig.Params().At(i).Type()) {
			return nil
		}
		i++
	}
	if i != len(call.ArgList) {
		return nil
	}
	return src
}

// yieldCall accepts only "if !yield(...) { return }" and the
// equivalent break from the iterator's sole loop.
func yieldCall(info *types2.Info, loop *syntax.ForStmt, yield *types2.Var) *syntax.CallExpr {
	guard, ok := loop.Body.List[0].(*syntax.IfStmt)
	if !ok || guard.Init != nil || guard.Else != nil || len(guard.Then.List) != 1 {
		return nil
	}
	switch stop := guard.Then.List[0].(type) {
	case *syntax.ReturnStmt:
		if stop.Results != nil {
			return nil
		}
	case *syntax.BranchStmt:
		if stop.Tok != syntax.Break || stop.Label != nil || stop.Target != loop {
			return nil
		}
	default:
		return nil
	}
	neg, ok := syntax.Unparen(guard.Cond).(*syntax.Operation)
	if !ok || neg.Op != syntax.Not {
		return nil
	}
	call, ok := syntax.Unparen(neg.X).(*syntax.CallExpr)
	if !ok || call.HasDots {
		return nil
	}
	callee, ok := syntax.Unparen(call.Fun).(*syntax.Name)
	if !ok || info.Uses[callee] != yield {
		return nil
	}

	return call
}

// Preserve discarded positions. For example, the caller of an iterator
// over "for _, v := range xs" binds its only variable at position 1.
func bindForwardedRange(dst, src *syntax.RangeClause) {
	outer := syntax.UnpackListExpr(dst.Lhs)
	inner := syntax.UnpackListExpr(src.Lhs)
	var lhs []syntax.Expr
	for _, n := range inner {
		if n.(*syntax.Name).Value == "_" {
			lhs = append(lhs, n)
			continue
		}
		if len(outer) == 0 {
			return
		}
		lhs = append(lhs, outer[0])
		outer = outer[1:]
	}
	if len(outer) != 0 {
		return
	}
	if len(lhs) == 2 {
		list := &syntax.ListExpr{ElemList: lhs}
		list.SetPos(dst.Pos())
		dst.Lhs = list
	}
	dst.X = src.X
}

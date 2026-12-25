// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// InterfaceArguments returns the entries of a fresh variadic slice.
// Never flatten a slice supplied by a caller with observable storage.
func InterfaceArguments(call *ir.CallExpr) (ir.Nodes, bool) {
	sig := call.Fun.Type()
	if !sig.IsVariadic() || !call.IsDDD || call.GoDefer || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 || len(call.Args) != sig.NumParams() {
		return nil, false
	}
	i := len(call.Args) - 1
	pack := call.Args[i]
	if !pack.Type().IsSlice() || !templateParameter(pack.Type().Elem()) || len(pack.Init()) != 0 {
		return nil, false
	}
	if pack.Op() == ir.ONIL {
		return call.Args[:i:i], true
	}
	lit, ok := pack.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSLICELIT || lit.Prealloc != nil || lit.RType != nil || int64(len(lit.List)) != lit.Len || len(lit.List) == 0 {
		return nil, false
	}
	for _, e := range lit.List {
		if e.Op() == ir.OKEY || !types.Identical(e.Type(), pack.Type().Elem()) {
			return nil, false
		}
	}
	return append(call.Args[:i:i], lit.List...), true
}

// Check the view of the argument list before changing the signature.
// A caller may only lose the slice header when nobody can observe its
// address or retain or replace any of its elements. Check the exported
// body and repeat the proof on every private copy read from an archive.
func argumentList(fn *ir.Func) *ir.Name {
	sig := fn.Type()
	i := sig.NumParams() - 1
	if i < 0 || i >= len(fn.Dcl) || !sig.Param(i).Type.IsSlice() || !templateParameter(sig.Param(i).Type.Elem()) {
		return nil
	}
	pack, ok := sig.Param(i).Nname.(*ir.Name)
	if !ok || pack.Curfn != fn || pack.Class != ir.PPARAM || fn.Dcl[i] != pack || pack.Addrtaken() {
		return nil
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE {
			return true
		}
		if n != pack {
			return w.children(n)
		}
		switch p := w.parent.(type) {
		case *ir.UnaryExpr:
			return (p.Op() != ir.OLEN && p.Op() != ir.OCAP) || len(p.Init()) != 0
		case *ir.RangeStmt:
			return p.X != pack || !argumentRange(fn, p)
		case *ir.CallExpr:
			target := directTarget(p)
			return target == nil || !templateSignature(target) || !p.IsDDD || len(p.Args) == 0 || p.Args[len(p.Args)-1] != pack || slices.Contains(p.Args[:len(p.Args)-1], ir.Node(pack))
		}
		return true
	}
	if w.visit(fn) {
		return nil
	}
	return pack
}

// ExpandInterfaceArguments changes a private instance's last parameter
// into a sequence of ordinary interface parameters. The call still
// evaluates all arguments once, before the first instruction of the body.
// The regular interface pass must discharge every resulting parameter.
func ExpandInterfaceArguments(fn *ir.Func, arity int) bool {
	sig := fn.Type()
	i := sig.NumParams() - 1
	pack := argumentList(fn)
	if pack == nil || arity < i {
		return false
	}
	elem := pack.Type().Elem()
	var slots []*ir.Name
	var args ir.Nodes
	fields := slices.Clone(sig.Params()[:i])
	for j := i; j < arity; j++ {
		sym := typecheck.LookupNum(".ownershipArg", j)
		x := ir.NewNameAt(pack.Pos(), sym, elem)
		x.Class, x.Curfn = ir.PPARAM, fn
		field := types.NewField(x.Pos(), sym, elem)
		field.Nname = x
		fields = append(fields, field)
		slots = append(slots, x)
		args.Append(x)
	}
	fn.Dcl = slices.Replace(fn.Dcl, i, i+1, slots...)
	fn.Nname.SetType(types.NewSignature(nil, fields, sig.Results()))
	var dead discardedLocals
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildrenWithHidden(n, edit)
		switch v := n.(type) {
		case *ir.UnaryExpr:
			if (v.Op() == ir.OLEN || v.Op() == ir.OCAP) && v.X == pack && len(v.Init()) == 0 {
				return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeInt64(int64(len(args))))
			}
		case *ir.CallExpr:
			if v.IsDDD && len(v.Args) > 0 && v.Args[len(v.Args)-1] == pack && directTarget(v) != nil {
				v.Args[len(v.Args)-1] = typecheck.MakeDotArgs(v.Pos(), pack.Type(), args)
			}
		case *ir.RangeStmt:
			if v.X == pack {
				return expandArgumentRange(fn, v, args, &dead)
			}
		}
		return n
	}
	ir.WithFunc(fn, func() {
		for i, n := range fn.Body {
			fn.Body[i] = edit(n)
		}
	})
	dead.remove(fn)
	return !anyWithHidden(fn, func(n ir.Node) bool { return n == pack })
}

func argumentRange(fn *ir.Func, loop *ir.RangeStmt) bool {
	if !loop.Def || loop.Prealloc != nil || loop.Label != nil || !declarationsOnly(loop.Init()) {
		return false
	}
	// A blank identifier is not a binding. A nested range can use
	// another blank key without changing the outer iteration.
	var bindings [2]ir.Node
	for i, v := range [...]ir.Node{loop.Key, loop.Value} {
		if v == nil || ir.IsBlank(v) {
			continue
		}
		x, ok := v.(*ir.Name)
		if !ok || x.Defn != loop || x.Addrtaken() || x.Class != ir.PAUTO || x.Curfn != fn {
			return false
		}
		bindings[i] = x
	}
	if writesIndices(loop.Body, bindings[0], bindings[1]) {
		return false
	}
	return !anyWithHidden(loop, func(n ir.Node) bool {
		switch n.Op() {
		case ir.OBREAK, ir.OCONTINUE, ir.OGOTO, ir.OLABEL, ir.OCLOSURE, ir.ODEFER, ir.OGO:
			return true
		case ir.ORANGE:
			return n != loop && n.(*ir.RangeStmt).X == loop.X
		}
		return false
	})
}

// A range over these arguments has a statically known trip count. Each
// iteration needs distinct local names, including type switch bindings.
// Keep outer destinations shared, and preserve the original return edges.
func expandArgumentRange(fn *ir.Func, loop *ir.RangeStmt, args ir.Nodes, dead *discardedLocals) ir.Node {
	ir.VisitList(loop.Init(), dead.collect)
	var locals discardedLocals
	ir.VisitList(loop.Body, locals.collect)
	var dcl []*ir.Name
	for _, v := range fn.Dcl {
		if locals.Has(v) {
			dcl = append(dcl, v)
			dead.Add(v)
		}
	}
	var list ir.Nodes
	for i, arg := range args {
		copies := make(map[ir.Node]ir.Node)
		if loop.Key != nil && !ir.IsBlank(loop.Key) {
			copies[loop.Key] = ir.NewBasicLit(loop.Pos(), loop.Key.Type(), constant.MakeInt64(int64(i)))
		}
		if loop.Value != nil && !ir.IsBlank(loop.Value) {
			copies[loop.Value] = arg
		}
		list.Append(copyFrameList(fn, dcl, loop.Body, copies)...)
	}
	return typecheck.Stmt(ir.NewBlockStmt(loop.Pos(), list))
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A wrapper is non-nil even when its cause is nil. Keep its own tag
// distinct from the tag of the innermost error. The latter occupies
// the message slot, which cannot be read as text under ErrorMatch.
const wrappedErrorTag = "?"

func unwrapSignature(m *types.Field) bool {
	sig := m.Type
	return m.Sym.Name == "Unwrap" && !sig.HasShape() && sig.Recv() != nil &&
		sig.Recv().Type.IsPtr() && sig.Recv().Type.Elem().IsStruct() &&
		sig.NumParams() == 0 && sig.NumResults() == 1 && sig.Result(0).Type == types.ErrorType
}

// Check the original body before dependency selection can remove it.
// Neither a method name nor the presence of an error field proves that
// the method is a pure projection.
func recordUnwrapMethods(pkg *ir.Package) {
	for _, fn := range pkg.Funcs {
		sig := fn.Type()
		recv := sig.Recv()
		if recv == nil || !recv.Type.IsPtr() || !concreteDeclaration(fn) || len(fn.Body) != 1 ||
			fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 {
			continue
		}
		_, name := types.SplitMethSuffix(fn.Sym().Name)
		if name != ".Unwrap" || sig.NumParams() != 0 || sig.NumResults() != 1 || sig.Result(0).Type != types.ErrorType {
			continue
		}
		sel, ok := singleReturn(fn.Body[0]).(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.ODOTPTR || sel.X != recv.Nname || sel.Selection == nil || sel.Selection.Type != types.ErrorType {
			continue
		}
		saveUnwrap(pkg, fn, sel.Selection)
	}
}

func saveUnwrap(pkg *ir.Package, fn *ir.Func, field *types.Field) {
	if pkg.OwnershipUnwrap == nil {
		pkg.OwnershipUnwrap = make(map[*ir.Func]*types.Field)
	}
	pkg.OwnershipUnwrap[fn] = field
}

// Return the operand of a verified Unwrap. A missing field means nil.
// An embedded type could promote a custom Is implementation. Exclude it
// even when the declared method set contains a simple Unwrap.
func recordCause(lit *ir.CompLitExpr) (ir.Node, bool) {
	for _, f := range lit.Type().Fields() {
		if f.Embedded != 0 {
			return nil, false
		}
	}
	var cause *types.Field
	for _, m := range lit.Type().Methods() {
		if m.Sym.Name == "Is" {
			return nil, false
		}
		if unwrapSignature(m) {
			cause = typecheck.Target.OwnershipUnwrap[m.Nname.(*ir.Name).Func]
		}
	}
	if cause == nil {
		return nil, false
	}
	for _, field := range lit.List {
		key, ok := field.(*ir.StructKeyExpr)
		if !ok {
			return nil, false
		}
		if key.Field == cause {
			v := key.Value
			if ir.IsNil(v) {
				return nil, true
			}
			x, _ := v.(*ir.Name)
			_, sentinel := sentinelName(v)
			return v, sentinel || errorLocal(x)
		}
	}
	return nil, true
}

// Only an errors.Is call may consult the cause. A plain comparison
// observes the outer tag, including when the same method has both
// wrapped and unwrapped returns.
func (g *errorGuards) matchError(v *ir.BinaryExpr, x *ir.Name, tag string) ir.Node {
	b := g.locals[x]
	eq := func(slot ir.Node, target string) ir.Node {
		return typecheck.Expr(ir.NewBinaryExpr(v.Pos(), ir.OEQ, slot, ir.NewString(v.Pos(), target)))
	}
	extra, match := g.matches[v]
	test := func(slot ir.Node) ir.Node {
		t := eq(slot, tag)
		for _, value := range extra {
			t = typecheck.Expr(ir.NewLogicalExpr(v.Pos(), ir.OOROR, t, eq(slot, value)))
		}
		return t
	}
	if v.Op() == ir.ONE {
		return typecheck.Conv(typecheck.Expr(ir.NewBinaryExpr(v.Pos(), ir.ONE, b.tag, ir.NewString(v.Pos(), tag))), v.Type())
	}
	result := test(b.tag)
	if match && tag != "" && v.X == x && g.limited[x] == ir.ErrorMatch {
		inner := ir.NewLogicalExpr(v.Pos(), ir.OANDAND, eq(b.tag, wrappedErrorTag), test(b.text))
		result = typecheck.Expr(ir.NewLogicalExpr(v.Pos(), ir.OOROR, result, inner))
	}
	return typecheck.Conv(result, v.Type())
}

// Flatten the matching path at construction. The source is a local
// error binding with no address or captures, so preceding result
// expressions cannot modify it. Copies and calls still transfer just
// two static strings, even for an arbitrarily deep chain.
func (g *errorGuards) wrapError(ret *ir.ReturnStmt, cause ir.Node) ir.Node {
	pos := ret.Pos()
	var init ir.Nodes
	var key ir.Node = ir.NewString(pos, "")
	if x, ok := sentinelName(cause); ok {
		key = ir.NewString(pos, sentinelTag(x))
	} else if x, ok := cause.(*ir.Name); ok && messageLocal(x) != nil {
		key = ir.NewString(pos, freshErrorTag)
	} else if ok {
		b := g.locals[x]
		if b.tag == nil || g.limited[x] == ir.ErrorPresence {
			reject(ret, "cannot verify the source of a wrapped error")
			return ret
		}
		key = b.tag
		if g.limited[x] == ir.ErrorMatch {
			tmp := typecheck.TempAt(pos, g.fn, types.Types[types.TSTRING])
			cond := ir.NewBinaryExpr(pos, ir.OEQ, b.tag, ir.NewString(pos, wrappedErrorTag))
			init = ir.Nodes{ir.NewAssignStmt(pos, tmp, b.tag), ir.NewIfStmt(pos, cond, ir.Nodes{ir.NewAssignStmt(pos, tmp, b.text)}, nil)}
			key = tmp
		}
	}
	ret.Results[len(ret.Results)-1] = key
	ret.Results.Append(ir.NewString(pos, wrappedErrorTag))
	ir.EditChildren(ret, g.edit)
	if len(init) == 0 {
		return ret
	}
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(init, ret)))
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A method may borrow its receiver and arguments for the call.
// A slice or string receiver copies only the header. Its backing
// storage follows the same loan rules as an explicit argument. The
// results must be pointer-free values, static text or certified errors, so
// no borrow of a receiver can follow it out of the frame.
func supportedMethod(fn *ir.Func) bool {
	t := fn.Type()
	recv := t.Recv()
	if recv == nil || t.HasShape() || t.IsVariadic() || fn.Wrapper() || fn.ABIWrapper() {
		return false
	}
	if syncOperation(fn) != "" {
		return true
	}
	base := recv.Type
	if pointer(base) || recordReceiver(base) {
		base = base.Elem()
	} else if !plain(base) && !view(base) && !base.IsString() {
		return false
	}
	if base.Sym() == nil || base.IsFullyInstantiated() {
		return false
	}
	for _, f := range t.Params() {
		if !copyValue(f.Type) && !smallAggregate(f.Type) && !pointer(f.Type) && !view(f.Type) {
			return false
		}
	}
	return plainResults(t) || socketResult(t) || markerSignature(t) || recordTextSignature(t) || errorSignature(t) ||
		checkedErrorSignature(t) && typecheck.Target.OwnershipSummaries[fn].ErrorResult
}

// A value method describing a zero-size marker (such as a byte order)
// can return static text. Directory layout depends only on the signature,
// including for methods omitted from a reduced archive.
func markerSignature(sig *types.Type) bool {
	recv := sig.Recv().Type
	return recv.IsStruct() && recv.Size() == 0 && !recv.HasPointers() && sig.NumParams() == 0 && sig.NumResults() == 1 &&
		sig.Result(0).Sym == nil && sig.Result(0).Type.IsString()
}

// A pointer-free record can select static text by inspecting its
// fields. Only a string literal may cross the result boundary.
func recordTextSignature(sig *types.Type) bool {
	t := sig.Recv().Type
	return pointer(t) && t.Elem().IsStruct() && sig.NumParams() == 0 &&
		sig.NumResults() == 1 && sig.Result(0).Sym == nil && sig.Result(0).Type.IsString()
}

func literalReturns(fn *ir.Func) bool {
	return !ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		return ok && (len(ret.Results) != 1 || ret.Results[0].Op() != ir.OLITERAL)
	})
}

// Verify the literal in the declaring package. Imported calls also
// require a checked summary, as for scalar results.
func literalMethod(fn *ir.Func) bool {
	if len(fn.Body) != 1 {
		return false
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	return ok && len(ret.Init()) == 0 && len(ret.Results) == 1 && ret.Results[0].Op() == ir.OLITERAL && len(ret.Results[0].Init()) == 0
}

func (c *checker) methodTarget(call *ir.CallExpr, sel *ir.SelectorExpr, deferred bool) *ir.Func {
	// Type checking rewrites x.M(a) to T.M(x, a). A method expression
	// on *T or on an embedding type can point to the same declaration
	// but require a different wrapper entry point.
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil || !supportedMethod(name.Func) || syncOperation(name.Func) != "" ||
		!types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) ||
		!c.functions[name.Func] && !name.Sym().Pkg.Direct && !importedMethod(sel, name) ||
		len(call.Args) != 1+name.Func.Type().NumParams() || deferred {
		reject(call, "method call requires a direct checked value or pointer receiver")
		return nil
	}
	if ir.Any(call.Args[0], func(n ir.Node) bool {
		deref, ok := n.(*ir.StarExpr)
		return ok && deref.Implicit()
	}) {
		reject(call, "implicit pointer dereference for a value method is unsupported")
		return nil
	}
	return name.Func
}

// A record with pointer fields is never an ordinary, transferable owner.
// Mutable links stay zero. A checked receiver can borrow a buffer or
// immutable text in addition to its scalar projections.
func stackRecord(t *types.Type) bool {
	return t.IsStruct() && t.Sym() != nil && !t.HasShape() && !t.IsFullyInstantiated() && t.HasPointers()
}

func recordReceiver(t *types.Type) bool { return t.IsPtr() && stackRecord(t.Elem()) }

func (c *checker) checkRecordReceiver() {
	r := c.fn.Type().Recv()
	if r == nil || !recordReceiver(r.Type) {
		return
	}
	p, ok := r.Nname.(*ir.Name)
	if !ok || p == nil || ir.IsBlank(p) {
		return
	}
	if !projectedUses(c.fn.Body, map[*ir.Name]bool{p: true}, true) {
		reject(c.fn, "record receiver requires scalar projections or a verified field borrow")
		return
	}
	c.live[p] = -1
}

// A record may initialize scalars and borrowed headers. Check fields
// in source order, even if the method does not read that field.
func (c *checker) recordLiteral(x ir.Node) bool {
	lit, ok := x.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
		return false
	}
	for _, elt := range lit.List {
		k, ok := elt.(*ir.StructKeyExpr)
		if !ok || len(k.Init()) != 0 {
			return false
		}
		switch {
		case scalar(k.Field.Type):
		case k.Field.Type.IsString() && textRecord(lit.Type().PtrTo()) && (staticText(k.Value) || c.textInputs[k]):
		case view(k.Field.Type) && bufferRecord(lit.Type().PtrTo()) && (nilBuffer(k.Value) || c.buffers.inputs[k] != nil):
		default:
			return false
		}
	}
	for _, elt := range lit.List {
		k := elt.(*ir.StructKeyExpr)
		if src := c.buffers.inputs[k]; src != nil {
			c.owner(src)
			c.effects.pass(src, nil)
		} else if !nilBuffer(k.Value) {
			c.value(k.Value)
		}
	}
	return true
}

func (c *checker) freshRecord(x ir.Node) bool {
	if x == nil || len(x.Init()) != 0 || !recordReceiver(x.Type()) || x.Type().Elem().Size() > ir.MaxImplicitStackVarSize {
		return false
	}
	switch x.Op() {
	case ir.ONEW:
		return x.(*ir.UnaryExpr).X.Op() == ir.OTYPE
	case ir.OPTRLIT:
		return c.recordLiteral(x.(*ir.AddrExpr).X)
	}
	return false
}

// Each record is initialized once and stays in its declaring frame.
func (c *checker) bindRecord(n *ir.AssignStmt) bool {
	x, ok := n.X.(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != c.fn || x.IsClosureVar() || c.live[x] != 0 {
		return false
	}
	switch {
	case stackRecord(x.Type()):
		if n.Y != nil && (!n.Def || x.Defn != n || !c.recordLiteral(n.Y)) {
			return false
		}
	case recordReceiver(x.Type()):
		if !n.Def || x.Defn != n || x.Addrtaken() || !c.freshRecord(n.Y) {
			return false
		}
	default:
		return false
	}
	c.declare(x)
	return true
}

func (c *checker) recordLoan(arg ir.Node) loan {
	if c.freshRecord(arg) {
		// A fresh, unnamed allocation cannot overlap another argument.
		return loan{}
	}
	if v, ok := arg.(*ir.AddrExpr); ok && v.Op() == ir.OADDR && len(v.Init()) == 0 {
		arg = v.X
	}
	if x, ok := arg.(*ir.Name); ok && x.Curfn == c.fn && !x.IsClosureVar() && x.Class == ir.PPARAM && borrowedRecord(x.Type()) && c.live[x] == -1 {
		return whole(x)
	}
	if x, ok := arg.(*ir.Name); ok && x.Curfn == c.fn && c.live[x] > 0 && (stackRecord(x.Type()) || recordReceiver(x.Type())) {
		return whole(x)
	}
	reject(arg, "record method requires a private receiver with zero links")
	return loan{}
}

// staticTarget identifies a named function or method declaration.
// The checker must still validate the receiver and any implicit
// conversions before using the declaration's summary.
func staticTarget(call *ir.CallExpr) *ir.Func {
	if call.Op() == ir.OCALLFUNC && call.Fun.Op() == ir.OMETHEXPR {
		if name := ir.MethodExprName(call.Fun); name != nil {
			return name.Func
		}
	}
	return directTarget(call)
}

// The importer can receive a concrete named type through a function
// result or instantiate a body which calls one of its methods. In either
// case the receiver declaration carries the original method directory.
// Require the summary of the exact declaration, never a wrapper or a
// same-named method reached through a different receiver.
func importedMethod(sel *ir.SelectorExpr, name *ir.Name) bool {
	fn := name.Func
	fact, ok := typecheck.Target.OwnershipSummaries[fn]
	if !ok || name != fn.Nname || name.Sym().Linkname != "" || sel.Selection == nil || sel.Sel == nil ||
		sel.Selection.Sym != sel.Sel || sel.Selection.Nname != name {
		return false
	}
	sig := fn.Type()
	recv := sig.Recv().Type
	t := recv
	if t.IsPtr() {
		t = t.Elem()
	}
	if t.Sym() == nil || t.Sym().Pkg == types.LocalPkg || t.Sym().Pkg != name.Sym().Pkg || ir.MethodSymSuffix(recv, sel.Sel, "") != name.Sym() {
		return false
	}
	// The method directory retains the source result types. Verify
	// each changed slot against its original declaration.
	decl := sel.Selection.Type
	if !fact.ErrorResult {
		return types.Identical(decl, sig)
	}
	addr := socketResultIndex(decl)
	if addr < 0 && !errorSignature(decl) || !checkedErrorSignature(sig) || sig.NumResults() != decl.NumResults()+1 ||
		!slices.Equal(decl.RecvParams(), sig.RecvParams()) {
		return false
	}
	for i, field := range decl.Results()[:decl.NumResults()-1] {
		if i == addr {
			if !types.IdenticalStrict(sig.Result(i).Type, rawSocketAddress()) {
				return false
			}
		} else if field != sig.Result(i) {
			return false
		}
	}
	return true
}

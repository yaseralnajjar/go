// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A message constructor returns a fresh non-nil error. Its only
// observable payload is the original string. As long as the result
// cannot escape, the caller can keep just that string. Each binding
// still has its own identity, even for two equal messages.
func messageSignature(t *types.Type) bool {
	return t.Recv() == nil && !t.IsVariadic() && !t.HasShape() && t.NumParams() == 1 &&
		borrowFormal(t.Param(0)) && t.Param(0).Type == types.Types[types.TSTRING] && t.NumResults() == 1 && t.Result(0).Type == types.ErrorType
}

// Check the constructor and the method together before reachability
// pruning can discard the method. Never infer this from a package name.
func messageFactories(pkg *ir.Package) map[*ir.Func]*ir.Func {
	methods := make(map[*types.Type]*ir.Func)
	singleReturn := func(fn *ir.Func) ir.Node {
		if !concreteDeclaration(fn) || fn.Pragma&^ir.Noinline != 0 || fn.Sym().Linkname != "" || len(fn.Body) != 1 {
			return nil
		}
		r, ok := fn.Body[0].(*ir.ReturnStmt)
		if !ok || len(r.Init()) != 0 || len(r.Results) != 1 || len(r.Results[0].Init()) != 0 {
			return nil
		}
		return r.Results[0]
	}
	for _, fn := range pkg.Funcs {
		recv := fn.Type().Recv()
		if recv == nil || !recv.Type.IsPtr() {
			continue
		}
		_, key := types.SplitMethSuffix(fn.Sym().Name)
		if key != ".Error" || fn.Type().NumParams() != 0 || fn.Type().NumResults() != 1 || fn.Type().Result(0).Type != types.Types[types.TSTRING] {
			continue
		}
		t := recv.Type.Elem()
		if !t.IsStruct() || t.NumFields() != 1 || t.Field(0).Type != types.Types[types.TSTRING] || customMatch(t) {
			continue
		}
		sel, ok := singleReturn(fn).(*ir.SelectorExpr)
		if ok && sel.Op() == ir.ODOTPTR && sel.X == recv.Nname && sel.Selection == t.Field(0) {
			methods[t] = fn
		}
	}
	if len(methods) == 0 {
		return nil
	}
	factories := make(map[*ir.Func]*ir.Func)
	for _, fn := range pkg.Funcs {
		if !messageSignature(fn.Type()) {
			continue
		}
		conv, ok := singleReturn(fn).(*ir.ConvExpr)
		if !ok || conv.Op() != ir.OCONVIFACE || conv.Type() != types.ErrorType || !inertValue(conv, fn) {
			continue
		}
		ptr, ok := conv.X.(*ir.AddrExpr)
		if !ok || ptr.Op() != ir.OPTRLIT {
			continue
		}
		lit, ok := ptr.X.(*ir.CompLitExpr)
		if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.List) != 1 || methods[lit.Type()] == nil {
			continue
		}
		field, ok := lit.List[0].(*ir.StructKeyExpr)
		if ok && field.Field == lit.Type().Field(0) && field.Value == fn.Type().Param(0).Nname {
			factories[fn] = methods[lit.Type()]
		}
	}
	return factories
}

// The summary is a complete replacement for the two verified bodies.
// No executable interface conversion, assertion or indirect call can
// remain. The normal string checker proves the payload's lifetime.
func lowerMessages(pkg *ir.Package, factories map[*ir.Func]*ir.Func, counts countProofs, publications messagePublications, stateless map[*types.Type]string) {
	omitted := make(map[*ir.Func]bool)
	// An interface selection can retain Error even when all of its
	// constructors are pruned. Only constructors get callable summaries.
	for _, method := range factories {
		omitted[method] = true
	}
	for _, fn := range pkg.Funcs {
		if factories[fn] != nil {
			saveSummary(pkg, fn, ir.OwnershipSummary{Result: messageResult, ReadOnly: []byte{0}})
			omitted[fn] = true
		} else if errorComparison(fn) {
			saveSummary(pkg, fn, ir.OwnershipSummary{Result: comparisonResult, ReadOnly: []byte{0}})
			omitted[fn] = true
		}
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !omitted[fn] {
			return false
		}
		fn.Body = nil
		return true
	})
	collectSentinels(pkg, stateless)
	var matches errorMatches
	for _, fact := range pkg.OwnershipSummaries {
		if fact.Result == comparisonResult {
			matches = make(errorMatches)
			for _, fn := range pkg.Funcs {
				ir.WithFunc(fn, func() { lowerComparisons(fn, matches) })
			}
			break
		}
	}
	if base.Errors() != 0 {
		return
	}
	lowerErrorResults(pkg, matches, counts)
	if base.Errors() != 0 {
		return
	}
	for _, fact := range pkg.OwnershipSummaries {
		if fact.Result == messageResult {
			for _, fn := range pkg.Funcs {
				ir.WithFunc(fn, func() {
					publications.collect(fn)
					lowerMessageUses(fn)
				})
			}
			break
		}
	}
}

func messageCall(n ir.Node) *ir.CallExpr {
	fn := directTarget(n)
	if fn == nil || typecheck.Target.OwnershipSummaries[fn].Result != messageResult {
		return nil
	}
	call := n.(*ir.CallExpr)
	if len(call.Init()) != 0 || len(call.Args) != 1 || call.GoDefer || len(call.KeepAlive) != 0 || call.IsDDD || call.DeferAt != nil {
		return nil
	}
	return call
}

// A direct New(s).Error() normally reaches us as an interface call
// whose initializer first saves the receiver in a compiler temporary.
// Consume that initializer only if it is exactly the receiver's single
// evaluation, so argument side effects occur in their original position.
func immediateReceiver(call *ir.CallExpr, recv ir.Node) ir.Node {
	if len(call.Init()) == 0 {
		return recv
	}
	x, ok := recv.(*ir.Name)
	if !ok || !x.AutoTemp() || x.Addrtaken() || x.Type() != types.ErrorType || len(call.Init()) != 1 {
		return nil
	}
	as, ok := call.Init()[0].(*ir.AssignStmt)
	if !ok || as.X != x || len(as.Init()) != 1 {
		return nil
	}
	d, ok := as.Init()[0].(*ir.Decl)
	if !ok || d.X != x || len(d.Init()) != 0 {
		return nil
	}
	return as.Y
}

// A local constructor evaluates its argument at the declaration.
// Keep that evaluation even when the only use is an identity test.
func messageLocal(x *ir.Name) *ir.AssignStmt {
	if errorLocal(x) {
		as, ok := x.Defn.(*ir.AssignStmt)
		if ok && as.Def && as.X == x && messageCall(as.Y) != nil {
			return as
		}
	}
	return nil
}

func lowerMessageUses(fn *ir.Func) {
	var locals map[*ir.Name]*ir.Name
	for i, x := range fn.Dcl {
		as := messageLocal(x)
		if as == nil {
			continue
		}
		if locals == nil {
			locals = make(map[*ir.Name]*ir.Name)
		}
		text := fn.NewLocal(x.Pos(), typecheck.LookupNum(".ownershipMessage", i), types.Types[types.TSTRING])
		text.Defn = as
		locals[x] = text
	}
	// All references to the binding must be consumed by this pass.
	known := func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok {
			_, sentinel := sentinelName(x)
			return locals[x] != nil || sentinel
		}
		return ir.IsNil(n) && len(n.Init()) == 0
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch v := n.(type) {
		case *ir.Decl:
			if text := locals[v.X]; text != nil {
				v.X = text
			}
		case *ir.AssignStmt:
			if x, ok := v.X.(*ir.Name); ok && locals[x] != nil && x.Defn == v {
				v.X, v.Y = locals[x], messageCall(v.Y).Args[0]
			}
		case *ir.CallExpr:
			if v.Op() == ir.OCALLINTER && len(v.Args) == 0 && !v.GoDefer && len(v.KeepAlive) == 0 {
				sel := v.Fun.(*ir.SelectorExpr)
				x, _ := sel.X.(*ir.Name)
				if sel.Sel.Name == "Error" && len(sel.Init()) == 0 {
					if text := locals[x]; text != nil && len(v.Init()) == 0 {
						return text
					}
					if call := messageCall(immediateReceiver(v, sel.X)); call != nil {
						return edit(call.Args[0])
					}
				}
			}
		case *ir.BinaryExpr:
			if (v.Op() == ir.OEQ || v.Op() == ir.ONE) && len(v.Init()) == 0 {
				x, _ := v.X.(*ir.Name)
				y, _ := v.Y.(*ir.Name)
				if (locals[x] != nil || locals[y] != nil) && known(v.X) && known(v.Y) {
					return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeBool((x == y) == (v.Op() == ir.OEQ)))
				}
			}
		}
		ir.EditChildren(n, edit)
		return n
	}
	for i, n := range fn.Body {
		fn.Body[i] = edit(n)
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && x.Class == ir.PFUNC && typecheck.Target.OwnershipSummaries[x.Func].Result == messageResult {
			reject(n, "error constructor requires a local binding or immediate Error call")
			return true
		}
		if x, ok := n.(*ir.Name); ok && locals[x.Canonical()] != nil {
			reject(x, "error message may only be compared or read with Error")
			return true
		}
		if closure, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range closure.Func.ClosureVars {
				if locals[v.Canonical()] != nil {
					reject(n, "error message cannot be captured")
					return true
				}
			}
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, n := range fn.Body {
		if check(n) {
			return
		}
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool {
		_, sentinel := sentinelName(x)
		return locals[x] != nil || sentinel
	})
}

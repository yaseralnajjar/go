// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An exported decoder or encoder often starts with _ = b[k] to ensure
// that all later reads or writes fit. Make that an obligation of every
// caller. A successful call needs at least k+1 elements, even when the
// caller has reserved more space in the backing array.
func recordPrefix(pkg *ir.Package, fn *ir.Func) {
	if !concreteDeclaration(fn) || !prefixCandidate(fn) || fn.Type().Recv() == nil && !types.IsExported(fn.Sym().Name) {
		return
	}
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || !ir.IsBlank(as.X) || len(as.Init()) != 0 {
		return
	}
	idx, ok := as.Y.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || len(idx.Init()) != 0 || len(idx.Index.Init()) != 0 || idx.X != fn.Type().Param(0).Nname {
		return
	}
	k := bound(idx.Index, -1)
	if k < 0 || k >= maxOwnedBytes/idx.Type().Size() {
		return
	}
	fact := pkg.OwnershipSummaries[fn]
	fact.MinLength = uint64(k + 1)
	fact.WordOrder = wordOrder(fn, fact.MinLength)
	saveSummary(pkg, fn, fact)
}

// A decoder wrapper that forwards its sole slice unchanged needs the
// same proof as its callee. Visit callees first so a chain of wrappers
// gets the contract independently of source order. A conditional call
// or a transformed argument needs a separate proof at the call site.
func forwardPrefixes(pkg *ir.Package) {
	if !hasContract(pkg) {
		return
	}
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			sig := fn.Type()
			if !concreteBody(fn) || sig.NumParams() != 1 || sig.NumResults() != 1 || len(fn.Body) != 1 || !prefixCandidate(fn) {
				continue
			}
			ret, ok := fn.Body[0].(*ir.ReturnStmt)
			if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
				continue
			}
			call, ok := ret.Results[0].(*ir.CallExpr)
			if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer {
				continue
			}
			name := ir.StaticCalleeName(call.Fun)
			if name == nil || name.Func == nil {
				continue
			}
			i := name.Func.Type().NumRecvs()
			if len(call.Args) != i+1 || call.Args[i] != sig.Param(0).Nname {
				continue
			}
			if callee := pkg.OwnershipSummaries[name.Func]; callee.MinLength != 0 {
				fact := pkg.OwnershipSummaries[fn]
				fact.MinLength = callee.MinLength
				if callee.WordOrder != 0 && fn.Pragma == 0 && fn.Sym().Linkname == "" && wordSignature(fn, fact.MinLength) && wordCall(call, name.Func) {
					fact.WordOrder = callee.WordOrder
				}
				saveSummary(pkg, fn, fact)
			}
		}
	})
}

func validPrefix(fn *ir.Func, fact ir.OwnershipSummary) bool {
	if fact.WordOrder != 0 && (fact.WordOrder > bigEndian || !wordSignature(fn, fact.MinLength) || !readsParam(fact.ReadOnly, fn.Type().NumRecvs())) {
		return false
	}
	return prefixCandidate(fn) && fact.MinLength <= uint64(maxOwnedBytes/fn.Type().Param(0).Type.Elem().Size())
}

func prefixCandidate(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() != nil {
		if !supportedMethod(fn) {
			return false
		}
	}
	if sig.IsVariadic() || sig.HasShape() || sig.NumParams() == 0 || !scalarResults(sig) {
		return false
	}
	x := sig.Param(0)
	return borrowFormal(x) && view(x.Type) && scalar(x.Type.Elem())
}

// Keep a check in the actual entry as well. Even an invalid caller
// cannot enter the body with a short slice. The original bounds hint
// and later constant indices can then use the same length fact.
func (c *checker) prefixGuard() ir.Node {
	fn := c.fn
	n := typecheck.Target.OwnershipSummaries[fn].MinLength
	if n == 0 {
		return nil
	}
	p := fn.Type().Param(0).Nname.(*ir.Name)
	c.requireLength(p, int64(n))
	return guardPrefix(fn.Body[0].Pos(), p, n)
}
func guardPrefix(pos src.XPos, p *ir.Name, n uint64) ir.Node {
	length := typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, p))
	short := ir.NewBinaryExpr(pos, ir.OLT, length, ir.NewInt(pos, int64(n)))
	trap := typecheck.Call(pos, typecheck.LookupRuntime("ownershipFatal"), nil, false)
	return typecheck.Stmt(ir.NewIfStmt(pos, short, ir.Nodes{trap}, nil))
}

type contractProof struct {
	target   *ir.Func
	argument ir.Node
}

type contractCalls map[*ir.CallExpr]contractProof

func (c *checker) checkPrefix(call *ir.CallExpr, fn *ir.Func, n uint64, deferred bool) {
	i := fn.Type().NumRecvs()
	if deferred || len(call.Args) <= i || c.minimumLength(call.Args[i]) < int64(n) {
		reject(call, "cannot prove required slice length for direct call")
		return
	}
	c.contractCalls[call] = contractProof{fn, call.Args[i]}
}

// Account for references introduced by lowering too. A stored function,
// callback, implicit wrapper or changed argument must never bypass a proof
// for a direct call.
func (calls contractCalls) verify(pkg *ir.Package) {
	if !hasContract(pkg) {
		return
	}
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		var fn *ir.Func
		switch x := n.(type) {
		case *ir.Name:
			if x.Class == ir.PFUNC {
				fn = x.Func
			}
		case *ir.SelectorExpr:
			if x.Op() == ir.OMETHEXPR {
				if name := ir.MethodExprName(x); name != nil {
					fn = name.Func
				}
			}
		}
		if fn != nil && (pkg.OwnershipSummaries[fn].MinLength != 0 || pkg.OwnershipSummaries[fn].IntRange != nil) {
			call, ok := parent.(*ir.CallExpr)
			i := fn.Type().NumRecvs()
			if r := pkg.OwnershipSummaries[fn].IntRange; r != nil {
				i = r.Param
			}
			if !ok || call.Op() != ir.OCALLFUNC || call.Fun != n || len(call.Args) <= i || calls[call] != (contractProof{fn, call.Args[i]}) {
				reject(parent, "argument contract requires a verified direct call")
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}
}

func hasContract(pkg *ir.Package) bool {
	for _, fact := range pkg.OwnershipSummaries {
		if fact.MinLength != 0 || fact.IntRange != nil {
			return true
		}
	}
	return false
}

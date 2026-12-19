// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A relay borrows its input and returns the identical pointer. The caller
// keeps the original storage class. No cleanup obligation is created in
// the callee. Mutations through the pointer are permitted, but the
// parameter itself must still hold the same pointer at every return.
func recordResultParam(pkg *ir.Package, fn *ir.Func) {
	sig := fn.Type()
	if !concreteBody(fn) || fn.Sym().Linkname != "" ||
		sig.NumParams() == 0 || sig.NumResults() != 1 || sig.Result(0).Sym != nil || !pointer(sig.Result(0).Type) {
		return
	}
	var origin *ir.Name
	invalid := ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		if len(ret.Results) != 1 {
			return true
		}
		p, ok := ret.Results[0].(*ir.Name)
		if !ok || p.Curfn != fn || p.Class != ir.PPARAM || origin != nil && origin != p {
			return true
		}
		origin = p
		return false
	})
	if invalid || origin == nil || ir.Reassigned(origin) {
		return
	}
	for i, f := range sig.Params() {
		if f.Nname == origin && types.Identical(f.Type, sig.Result(0).Type) {
			saveSummary(pkg, fn, ir.OwnershipSummary{Result: firstParamResult + uint64(i)})
			return
		}
	}
}

func returnsFormal(fn *ir.Func, value ir.Node) bool {
	i, ok := resultParam(fn)
	return ok && fn.Type().Param(i).Nname == value
}

// relaySource reports which evaluated argument supplies a call's pointer.
func relaySource(n ir.Node) ir.Node {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC {
		return nil
	}
	f, ok := call.Fun.(*ir.Name)
	if !ok || f.Class != ir.PFUNC {
		return nil
	}
	if i, ok := resultParam(f.Func); ok {
		return call.Args[i]
	}
	return nil
}

// identityArgument recognizes a local function whose entire body returns
// its sole argument unchanged. Evaluating this call only evaluates the
// argument. Other pointer-returning helpers can read or mutate its storage.
func identityArgument(call *ir.CallExpr) ir.Node {
	if len(call.Args) != 1 || len(call.Init()) != 0 || relaySource(call) == nil {
		return nil
	}
	fn := call.Fun.(*ir.Name).Func
	if !concreteBody(fn) || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 || !returnsFormal(fn, ret.Results[0]) {
		return nil
	}
	return call.Args[0]
}

// relayRoots records which argument keeps a returned pointer live across
// sibling evaluations. A negative index means several arguments use the
// same root. A scalar copied from a returned pointer carries no loan.
type relayRoots struct {
	index map[*ir.Name]int
	only  int // sole argument carrying a returned loan, or -1 if several do
}

func (roots *relayRoots) add(root *ir.Name, i int) {
	if roots.index == nil {
		roots.index = make(map[*ir.Name]int)
		roots.only = i
	} else if roots.only != i {
		roots.only = -1
	}
	if prev, found := roots.index[root]; found && prev != i {
		i = -1
	}
	roots.index[root] = i
}

// A nested call can run while the enclosing call evaluates its arguments.
// Keep an alias result away from sibling computations on its root. Plain
// borrow arguments are checked by the usual byte-range rules. Visit each
// sibling once, regardless of the number of independent relay arguments.
func (roots *relayRoots) check(call *ir.CallExpr, borrowRoots map[*ir.Name]*ir.Name) {
	if len(roots.index) == 0 {
		return
	}
	for i, a := range call.Args {
		if i == roots.only {
			continue
		}
		sibling := func(p *ir.Name) bool {
			p = p.Canonical()
			if x := borrowRoots[p]; x != nil {
				p = x
			}
			idx, found := roots.index[p]
			return found && idx != i
		}
		usesRoot := func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.Name:
				return sibling(n)
			case *ir.ClosureExpr:
				for _, p := range n.Func.ClosureVars {
					if sibling(p) {
						return true
					}
				}
			}
			return false
		}
		if siblingUses(a, usesRoot) {
			reject(a, "sibling computation uses the root of a pointer relay")
		}
	}
}

// A plain borrow gets its alias check from the byte range it carries. Its
// indices and slice bounds are separate scalar evaluations, as are arguments
// evaluated by a call that supplies the base of the borrow.
func siblingUses(a ir.Node, usesRoot func(ir.Node) bool) bool {
	// A checked getter only takes a fixed address. Its sole operand
	// is a name, so there is no sibling computation to inspect.
	// The enclosing call still checks the two borrowed ranges.
	if fn := fieldGetter(a); fn != nil && fieldArgument(a.(*ir.CallExpr), fn) != nil {
		return false
	}
	if !a.Type().IsPtr() && !view(a.Type()) {
		return ir.Any(a, usesRoot)
	}
	for {
		switch n := a.(type) {
		case *ir.Name:
			return false
		case *ir.CallExpr:
			arg := identityArgument(n)
			if arg == nil {
				return ir.Any(n, usesRoot)
			}
			a = arg
		case *ir.AddrExpr:
			a = n.X
		case *ir.StarExpr:
			a = n.X
		case *ir.SelectorExpr:
			a = n.X
		case *ir.ConvExpr:
			a = n.X
		case *ir.IndexExpr:
			if ir.Any(n.Index, usesRoot) {
				return true
			}
			a = n.X
		case *ir.SliceExpr:
			for _, bound := range []ir.Node{n.Low, n.High, n.Max} {
				if bound != nil && ir.Any(bound, usesRoot) {
					return true
				}
			}
			a = n.X
		default:
			return ir.Any(n, usesRoot)
		}
	}
}

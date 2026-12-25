// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// PlaceCollections builds returned collections directly in fresh caller
// slots. One graph then covers construction, sibling borrows and destruction
// of the backing array and its elements. Run before method specialization
// so calls on borrowed receivers see the enclosing function's bindings.
func PlaceCollections(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	projectBundles(pkg, read)
	p := collectionPlacement{
		pkg: pkg, read: read,
		costs: make(map[*ir.Func]int),
		used:  make(map[*ir.Func]bool),
	}
	// As for slice updates, bound duplication through call graph diamonds.
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !collectionBuilder(fn) && !(protocolMethod(fn) && testsProtocol(fn) && tailFrame(fn)) {
				continue
			}
			p.costs[fn] = recordCost(fn)
			p.budget += 8 * p.costs[fn]
		}
	})
	if p.budget == 0 && len(pkg.OwnershipTemplates) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		if concreteDeclaration(fn) && !exportCollection(fn) {
			ir.WithFunc(fn, func() { p.expand(fn, fn) })
		}
	}
	// A method placed in main must not also be compiled with
	// unresolved receiver fields. As with an imported template,
	// any remaining reference must be diagnosed by verifyTemplates.
	if base.Ctxt.Pkgpath == "main" {
		pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
			if !p.used[fn] || !protocolMethod(fn) || !testsProtocol(fn) {
				return false
			}
			markTemplate(pkg, fn)
			fn.Body = nil
			return true
		})
	}
	// Method retention belongs to selectFunctions. A method may still
	// be needed for an interface even with no direct references.
	discardUnreferenced(pkg, func(fn *ir.Func) bool { return p.used[fn] && !exportCollection(fn) })
}

type collectionPlacement struct {
	pkg    *ir.Package
	read   func(*ir.Package, *ir.Func) *ir.Func
	costs  map[*ir.Func]int
	used   map[*ir.Func]bool
	budget int
}

// Collections have no callable owner ABI. The caller needs the
// construction paths to prove the lifetime of each element.
func collectionSignature(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.IsVariadic() || sig.HasShape() || fn.Sym().Linkname != "" || fn.Wrapper() || fn.ABIWrapper() || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	owner := false
	for _, f := range sig.Results() {
		switch {
		case ownsElements(f.Type):
			owner = true
		case scalar(f.Type), fixedSlice(f.Type), f.Type == types.ErrorType:
		default:
			return false
		}
	}
	return owner
}

// CollectionTemplate identifies a body that requires caller result slots.
// It must never be materialized as a callable interface instance.
func CollectionTemplate(pkg *ir.Package, fn *ir.Func) bool {
	return pkg.OwnershipTemplates[fn] && collectionSignature(fn)
}

func collectionBuilder(fn *ir.Func) bool {
	return concreteDeclaration(fn) && fn.Pragma == 0 && !fn.Nname.Addrtaken() &&
		collectionSignature(fn) && tailFrame(fn)
}

// A receiver can build a collection to assemble a single result.
// Its private builder and the receiver must be checked in the same
// frame, where the concrete interface fields are known.
func collectionMethod(fn *ir.Func) bool {
	sig := fn.Type()
	if sig.Recv() == nil || !recordTransferInputs(fn, false) {
		return false
	}
	return sig.NumResults() == 2 && sig.Result(1).Type == types.ErrorType &&
		(fixedSlice(sig.Result(0).Type) || sig.Result(0).Type.IsString())
}

func usesCollection(fn *ir.Func) bool {
	return ir.Any(fn, func(n ir.Node) bool {
		call, ok := n.(*ir.CallExpr)
		if !ok {
			return false
		}
		target := collectionTarget(call)
		return target != nil && collectionSignature(target)
	})
}

func exportCollection(fn *ir.Func) bool {
	return base.Ctxt.Pkgpath != "main" && base.Flag.Cfg.OwnershipRoots != nil &&
		(collectionBuilder(fn) || fn.Pragma == 0 && tailFrame(fn) && (collectionMethod(fn) && usesCollection(fn) || protocolMethod(fn) && testsProtocol(fn)))
}

// Select dependencies first. A checked archive carries a typed body,
// never executable code or a trusted effect for a placement template.
func exportCollections(pkg *ir.Package) {
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !concreteDeclaration(fn) || !exportCollection(fn) {
			return false
		}
		markTemplate(pkg, fn)
		fn.Body = nil
		return true
	})
}

func collectionTarget(call *ir.CallExpr) *ir.Func {
	if call.Op() != ir.OCALLFUNC {
		return nil
	}
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR && sel.Selection != nil {
		if name := ir.MethodExprName(sel); name != nil && name.Func != nil && name.Func.Type().Recv() != nil && types.IdenticalStrict(sel.X.Type(), name.Func.Type().Recv().Type) {
			return name.Func
		}
		return nil
	}
	return directTarget(call)
}

// Only fresh destinations can be initialized before the call returns.
// Reused scalar and error destinations commit after the frame exits.
// Check the front end's tuple temporaries before removing their stores.
func collectionBinding(fn *ir.Func, n ir.Node) (ir.Nodes, *ir.CallExpr) {
	switch as := n.(type) {
	case *ir.AssignStmt:
		x, ok := as.X.(*ir.Name)
		call, _ := as.Y.(*ir.CallExpr)
		if ok && as.Def && x.Defn == as && x.Class == ir.PAUTO && !x.Addrtaken() && sourceName(fn, x) && recordDecl(as, x) {
			return ir.Nodes{x}, call
		}
	case *ir.AssignListStmt:
		if recordResultBindings(fn, as) {
			for _, dst := range as.Lhs {
				x := dst.(*ir.Name)
				if !ir.IsBlank(x) && x.Defn != as && !scalar(x.Type()) && x.Type() != types.ErrorType {
					return nil, nil
				}
			}
			call := resultInvocation(as.Rhs)
			if call != nil && call.Op() == ir.OCALLFUNC && verifiedResultTemps(fn, call.Fun.Type(), resultCallInit(as.Rhs[0]), as.Rhs) {
				return as.Lhs, call
			}
		}
	}
	return nil, nil
}

func (p *collectionPlacement) expand(caller, body *ir.Func) {
	rewriteStatements(body, func(n ir.Node) ir.Nodes {
		lhs, call := collectionBinding(caller, n)
		if call == nil || call.Op() != ir.OCALLFUNC {
			return nil
		}
		target := collectionTarget(call)
		cost := p.costs[target]
		imported := p.pkg.OwnershipTemplates[target] && (collectionSignature(target) || collectionMethod(target) || protocolMethod(target))
		if cost == 0 && !imported || cost > p.budget || len(lhs) != target.Type().NumResults() {
			return nil
		}
		frame := readFrame(p.pkg, target, p.read)
		if frame == nil || !tailFrame(frame) || !recordReturns(frame.Body) {
			return nil
		}
		protocol := protocolMethod(target) && testsProtocol(frame)
		if imported {
			if !protocol && !collectionSignature(target) && !usesCollection(frame) {
				return nil
			}
			if cost == 0 {
				cost = recordCost(frame)
				p.costs[target] = cost
				p.budget += 8 * cost
			}
		}
		var copies map[*ir.Name]*ir.Name
		if protocol {
			copies = protocolBindings(caller, frame, call)
		} else {
			copies = sliceFrameBindings(caller, frame, call, false)
		}
		if copies == nil {
			return nil
		}
		results := collectionResults{lhs: lhs, copies: copies, protocol: protocol}
		if !results.bind(frame) {
			return nil
		}
		if imported {
			RecordTemplateCalls(p.pkg, frame)
		}
		p.used[target] = true
		p.budget -= cost
		// Preserve the old values during argument evaluation and on
		// exceptional exits. Snapshot the entire tuple before publishing
		// any update, including repeated destinations, from left to right.
		var stores ir.Nodes
		for i, dst := range lhs {
			x := dst.(*ir.Name)
			if ir.IsBlank(x) || x.Defn == n {
				continue
			}
			if len(stores) == 0 {
				results.lhs = slices.Clone(lhs)
			}
			tmp := caller.NewLocal(call.Pos(), typecheck.LookupNum(".ownershipResult", len(caller.Dcl)), x.Type())
			results.lhs[i] = tmp
			stores.Append(typecheck.Stmt(ir.NewAssignStmt(call.Pos(), x, tmp)))
		}
		results.place(caller, frame, call)
		p.expand(caller, frame)
		return append(frame.Body, stores...)
	})
}

type collectionResults struct {
	lhs      ir.Nodes
	copies   map[*ir.Name]*ir.Name
	outputs  ir.NameSet // named outputs read or written in the frame
	early    bool
	protocol bool
}

// All exits must give each destination the same independent root.
// Siblings are plain reads so their stores cannot replay effects.
func (r *collectionResults) bind(fn *ir.Func) bool {
	roots := make(ir.Nodes, len(r.lhs))
	return !ir.Any(fn, func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.SwitchStmt, *ir.RangeStmt, *ir.SelectStmt:
			return ir.Any(n, func(x ir.Node) bool { return x.Op() == ir.ORETURN })
		case *ir.Name:
			if n.Class == ir.PPARAMOUT {
				r.outputs.Add(n)
				return n.Addrtaken()
			}
		case *ir.ReturnStmt:
			r.early = r.early || n != fn.Body[len(fn.Body)-1]
			n.Results = recordReturnValues(fn, n)
			if len(n.Init()) != 0 || len(n.Results) != len(r.lhs) {
				return true
			}
			for i, v := range n.Results {
				t := fn.Type().Result(i).Type
				if len(v.Init()) != 0 || !types.IdenticalStrict(v.Type(), t) {
					return true
				}
				if r.protocol && !ir.IsBlank(r.lhs[i]) && protocolResult(fn, n.Results, i) {
					continue
				}
				x, ok := v.(*ir.Name)
				if !ok {
					if i == 0 && t.IsString() && v.Op() == ir.OCALLFUNC && !ir.IsBlank(r.lhs[i]) && !r.early {
						continue
					}
					if ownsElements(t) || v.Op() != ir.OLITERAL && !plainNil(v) {
						return true
					}
					continue
				}
				if !sourceName(fn, x) || x.Addrtaken() {
					return true
				}
				if !ownsElements(t) {
					// A top-level local returned on the only exit can use
					// the fresh destination throughout construction.
					if fixedSlice(t) && !r.early && x.Class == ir.PAUTO && r.copies[x] == nil &&
						!ir.IsBlank(r.lhs[i]) && types.IdenticalStrict(t, r.lhs[i].Type()) {
						for _, op := range fn.Body {
							if as, ok := op.(*ir.AssignStmt); ok && as.X == x && recordDecl(as, x) {
								r.copies[x] = r.lhs[i].(*ir.Name)
							}
						}
					}
					continue
				}
				dst := r.lhs[i].(*ir.Name)
				if x.Class != ir.PAUTO && x.Class != ir.PPARAMOUT || ir.IsBlank(dst) || !types.IdenticalStrict(dst.Type(), t) {
					return true
				}
				// The mapping between source roots and destinations must be one-to-one.
				if roots[i] != nil && roots[i] != x || r.copies[x] != nil && r.copies[x] != dst {
					return true
				}
				roots[i] = x
				r.copies[x] = dst
			}
		}
		return false
	})
}

func (r *collectionResults) place(caller, frame *ir.Func, call *ir.CallExpr) {
	var prefix ir.Nodes
	declare := func(x *ir.Name, v ir.Node) ir.Node {
		as := ir.NewAssignStmt(x.Pos(), x, v)
		x.Defn = nil
		if v != nil {
			as.Def, x.Defn = true, as
		}
		as.PtrInit().Append(ir.NewDecl(x.Pos(), ir.ODCL, x))
		return typecheck.Stmt(as)
	}
	// Initialize named outputs on each invocation. Redirect declarations
	// of ordinary locals too, preserving nil Defn on zero declarations.
	for _, x := range frame.Dcl {
		dst := r.copies[x]
		switch x.Class {
		case ir.PPARAMOUT:
			if !r.outputs.Has(x) {
				continue
			}
			if dst == nil {
				dst = caller.NewLocal(x.Pos(), x.Sym(), x.Type())
				r.copies[x] = dst
			}
			prefix.Append(declare(dst, nil))
		case ir.PAUTO:
			if dst != nil {
				dst.Defn = x.Defn
			} else {
				x.Curfn = caller
				caller.Dcl = append(caller.Dcl, x)
			}
		}
	}
	frame.Body = bindFrame(caller, frame, call, frame.Body, r.copies)
	if r.early {
		for _, v := range r.lhs {
			if !ir.IsBlank(v) && !ownsElements(v.Type()) {
				prefix.Append(declare(v.(*ir.Name), nil))
			}
		}
	}
	lowerFrameExits(caller, frame, r.early, func(ret *ir.ReturnStmt, out ir.Nodes) ir.Nodes {
		for i, v := range ret.Results {
			if ownsElements(v.Type()) || ir.IsBlank(r.lhs[i]) || v == r.lhs[i] {
				continue
			}
			x := r.lhs[i].(*ir.Name)
			if r.early {
				out.Append(typecheck.Stmt(ir.NewAssignStmt(ret.Pos(), x, v)))
			} else {
				out.Append(declare(x, v))
			}
		}
		return out
	})
	frame.Body = append(prefix, frame.Body...)
}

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

// A bundle groups existing record pointers without transferring the
// records themselves. Only a literal constructor that maps parameters
// one-to-one to fields can provide projections. The signature alone is
// never evidence of this mapping.
func bundleInputs(sig *types.Type) bool {
	if sig.NumParams() == 0 || sig.NumResults() != 1 || !recordReceiver(sig.Result(0).Type) || sig.Result(0).Type.Elem().NumFields() != sig.NumParams() {
		return false
	}
	for _, p := range sig.Params() {
		if !p.Type.IsPtr() || !p.Type.Elem().IsStruct() {
			return false
		}
	}
	return true
}

// Expose the original receivers before specializing their methods.
// No new name, slot or drop is introduced, including when two fields
// refer to the same object. The ordinary checker sees every use.
func projectBundles(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	plans := make(map[*ir.Func]*recordInit)
	lookup := func(fn *ir.Func) *recordInit {
		if fn == nil || fn.Type().NumParams() == 0 || !recordFactorySignature(fn) || !bundleInputs(fn.Type()) {
			return nil
		}
		if plan, ok := plans[fn]; ok {
			return plan
		}
		body := fn
		if fn.Sym().Pkg != types.LocalPkg {
			if !pkg.OwnershipTemplates[fn] {
				return nil
			}
			body = readFrame(pkg, fn, read)
		}
		if body == nil {
			return nil
		}
		plan := recordFactory(body)
		plans[fn] = plan
		return plan
	}
	for _, fn := range pkg.Funcs {
		if !concreteDeclaration(fn) {
			continue
		}
		writes := indexOracle(fn)
		var candidates bundleProjections
		visitStatements(fn, func(stmt ir.Node) {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || !as.Def {
				return
			}
			target := directTarget(as.Y)
			plan := lookup(target)
			if plan == nil {
				return
			}
			x := recordLocal(fn, as)
			if x == nil || x.Defn != as || !recordDecl(as, x) || writes().Reassigned(x) {
				return
			}
			call := directRecordCall(as.Y, target)
			if call == nil {
				return
			}
			fields := plan.bundleFields(fn, call, writes())
			if fields == nil {
				return
			}
			if candidates == nil {
				candidates = make(bundleProjections)
			}
			candidates[x] = fields
		})
		if len(candidates) > 0 {
			candidates.lower(fn)
		}
	}
}

type bundleProjections map[*ir.Name]map[*types.Field]*ir.Name

func (plan *recordInit) bundleFields(fn *ir.Func, call *ir.CallExpr, writes *ir.ReassignOracle) map[*types.Field]*ir.Name {
	if len(call.Args) != len(plan.slots) {
		return nil
	}
	fields := make(map[*types.Field]*ir.Name, len(plan.slots))
	for i, arg := range call.Args {
		x, ok := arg.(*ir.Name)
		f := plan.lit.List[plan.slots[i]].(*ir.StructKeyExpr).Field
		if !ok || x.Class != ir.PAUTO && x.Class != ir.PPARAM || !sourceName(fn, x) || x.Addrtaken() || writes.Reassigned(x) || !types.IdenticalStrict(x.Type(), f.Type) {
			return nil
		}
		fields[f] = x
	}
	return fields
}

// A field may supply a selector base or call argument, never a store
// destination or an address. Validate all uses before editing any.
func (p bundleProjections) lower(fn *ir.Func) {
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, v := range n.Func.ClosureVars {
				delete(p, v.Canonical())
			}
		case *ir.Name:
			fields := p[n]
			if fields == nil || w.parent == n.Defn || w.parent.Op() == ir.ODCL && w.grand == n.Defn {
				return false
			}
			sel, ok := w.parent.(*ir.SelectorExpr)
			if !ok || sel.Op() != ir.ODOTPTR || sel.X != n || sel.Prealloc != nil || len(sel.Init()) != 0 || fields[sel.Selection] == nil || !bundleRead(sel, w.grand) {
				delete(p, n)
			}
			return len(p) == 0
		}
		return w.children(n)
	}
	w.visit(fn)
	if len(p) == 0 {
		return
	}
	var dead discardedLocals
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return nil
		}
		x, _ := as.X.(*ir.Name)
		if p[x] == nil || x.Defn != as {
			return nil
		}
		dead.Add(x)
		return ir.Nodes{typecheck.Stmt(ir.NewBlockStmt(as.Pos(), nil))}
	})
	var replace func(ir.Node) ir.Node
	replace = func(n ir.Node) ir.Node {
		if sel, ok := n.(*ir.SelectorExpr); ok {
			x, _ := sel.X.(*ir.Name)
			if src := p[x][sel.Selection]; src != nil {
				return src
			}
		}
		ir.EditChildrenWithHidden(n, replace)
		return n
	}
	replace(fn)
	dead.remove(fn)
}

func bundleRead(sel *ir.SelectorExpr, parent ir.Node) bool {
	switch p := parent.(type) {
	case *ir.SelectorExpr:
		return p.Op() == ir.ODOTPTR && p.X == sel
	case *ir.CallExpr:
		return p.Op() == ir.OCALLFUNC && slices.Contains(p.Args, ir.Node(sel))
	}
	return false
}

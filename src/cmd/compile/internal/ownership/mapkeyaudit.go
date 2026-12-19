// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func localKeys(pkg *ir.Package, m *ir.Name) *ir.OwnershipMapKeys {
	if pkg.OwnershipMapKeys == nil {
		pkg.OwnershipMapKeys = make(map[*ir.Name]*ir.OwnershipMapKeys)
	}
	keys := pkg.OwnershipMapKeys[m]
	if keys == nil {
		keys = new(ir.OwnershipMapKeys)
		pkg.OwnershipMapKeys[m] = keys
	}
	return keys
}

// A stack address can change when a stack moves. A local identity
// requires a fresh allocation from our allocator or a checked factory.
// Recheck the result once every local function has a summary.
func localIdentity(fn *ir.Func, p *ir.Name, provisional bool) bool {
	if p == nil || p.Class != ir.PAUTO || p.Curfn != fn || p.Addrtaken() || p.AutoTemp() || p.IsClosureVar() ||
		!pointer(p.Type()) || p.Type().HasShape() || !validOwnedBytes(p.Type().Elem().Size()) {
		return false
	}
	as, ok := p.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != p {
		return false
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || !types.Identical(call.Type(), p.Type()) {
		return false
	}
	if plainRuntimeCall(call, "ownershipAlloc", 1) {
		size := call.Args[0]
		sig := call.Fun.Type()
		return sig.NumParams() == 1 && sig.NumResults() == 1 && sig.Param(0).Type.IsUintptr() &&
			types.Identical(sig.Result(0).Type, p.Type()) && len(size.Init()) == 0 &&
			size.Type().IsUintptr() && bound(size, -1) == p.Type().Elem().Size()
	}
	return freshPointerCall(call, provisional)
}

// Keep an immutable argument in place during deferred replay. Like the
// map descriptor, its binding must span the whole function body.
func (c *checker) fixedLocalKey(arg ir.Node) bool {
	p, ok := arg.(*ir.Name)
	return ok && c.live[p] == 1 && localIdentity(c.fn, p, true) && !ir.Reassigned(p)
}

// A lookup or deletion needs the address only at the access. An
// insertion, including one through a helper, extends the obligation
// until the entry or the table is gone.
func recordLocalKey(pkg *ir.Package, m *ir.Name, key ir.Node, store bool) bool {
	p, ok := key.(*ir.Name)
	if !ok || m.Class != ir.PAUTO && m.Class != ir.PPARAM ||
		!identityMap(m.Type()) || !types.Identical(m.Type().Key(), p.Type()) || !localIdentity(m.Curfn, p, true) {
		return false
	}
	keys := localKeys(pkg, m)
	if keys.Uses == nil {
		keys.Uses = make(map[*ir.Name]bool)
	}
	keys.Uses[p] = store || keys.Uses[p]
	return true
}

func verifiedLocalKey(fn *ir.Func, table, key ir.Node, store bool) bool {
	m, ok := table.(*ir.Name)
	p, owner := key.(*ir.Name)
	if !ok || !owner || m.Curfn != fn || m.Class != ir.PAUTO && m.Class != ir.PPARAM || m.Addrtaken() || m.IsClosureVar() ||
		!identityMap(m.Type()) || !localIdentity(fn, p, false) || !types.Identical(m.Type().Key(), p.Type()) {
		return false
	}
	keys := typecheck.Target.OwnershipMapKeys[m]
	if keys == nil {
		return false
	}
	retained, ok := keys.Uses[p]
	return ok && (!store || retained)
}

// CheckMapKeys verifies the lifetimes again after ordering, just before
// map operands are replaced by private descriptors and integer words.
func CheckMapKeys(fn *ir.Func, names []*ir.Name) bool {
	return checkLocalKeys(fn, names, nil)
}

func checkLocalKeys(fn *ir.Func, names []*ir.Name, moved ir.NameSet) bool {
	var tables map[*ir.Name]*ir.OwnershipMapKeys
	for _, m := range names {
		keys := typecheck.Target.OwnershipMapKeys[m]
		if keys == nil || len(keys.Uses) == 0 {
			continue
		}
		if tables == nil {
			tables = make(map[*ir.Name]*ir.OwnershipMapKeys)
		}
		tables[m] = keys
	}
	if len(tables) == 0 {
		return true
	}
	if problem := verifyKeyLifetimes(fn, tables, moved); problem != "" {
		reject(fn, problem)
		return false
	}
	return true
}

// Project the cleanup stack onto tables and their identity owners. A
// table nested inside a key's lifetime needs no per-entry proof. For
// the opposite order, check that the entry ends before the key. Only
// the generated clear discharges the table itself.
func verifyKeyLifetimes(fn *ir.Func, tables map[*ir.Name]*ir.OwnershipMapKeys, moved ir.NameSet) string {
	var oracle ir.ReassignOracle
	oracle.Init(fn)
	g := newForwardGraph()
	for m, keys := range tables {
		if m.Curfn != fn || m.Class != ir.PAUTO && m.Class != ir.PPARAM || m.Addrtaken() ||
			m.IsClosureVar() || !identityMap(m.Type()) || oracle.Reassigned(m) {
			return "invalid map binding for a local pointer key"
		}
		owned := m.Class == ir.PAUTO && !typecheck.Target.OwnershipNilMaps[m]
		if owned {
			as, ok := m.Defn.(*ir.AssignStmt)
			if !ok || !as.Def || as.X != m || as.Y == nil || as.Y.Op() != ir.OMAKEMAP || !types.Identical(as.Y.Type(), m.Type()) {
				return "invalid local map acquisition"
			}
		} else if m.Class == ir.PPARAM {
			// The caller keeps the table live. Track its uses for the
			// removal proof, but never push it on the local cleanup stack.
			if rangeParam(fn, m) < 0 || len(keys.Drops) != 0 {
				return "invalid borrowed table for a local pointer key"
			}
		}
		if owned || m.Class == ir.PPARAM {
			g.uses[m] = nil
		}
		for p, retained := range keys.Uses {
			if retained && typecheck.Target.OwnershipNilMaps[m] {
				return "cannot store a local pointer key in a nil map"
			}
			if !types.Identical(m.Type().Key(), p.Type()) {
				return "incorrect pointer type for a local map key"
			}
			if moved.Has(p) {
				return "cannot transfer a local owner used as a map key"
			}
			if _, seen := g.uses[p]; !seen {
				if !localIdentity(fn, p, false) || oracle.Reassigned(p) {
					return "local pointer key needs a stable, fresh owner"
				}
				g.uses[p] = nil
			}
		}
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "cannot verify control flow for local pointer keys"
	}
	parent := make(map[*ir.Name]*ir.Name)
	live := func(top, x *ir.Name) bool {
		for ; top != nil; top = parent[top] {
			if top == x {
				return true
			}
		}
		return false
	}
	problem := verifyObligations(g.forward, entry, "missing release of a local pointer key or map", func(point *flowPoint, top **ir.Name) string {
		for _, u := range point.uses {
			if u.root.Class != ir.PPARAM && !live(*top, u.root) {
				return "map or local pointer key used outside its lifetime"
			}
		}
		n := g.forward.stmt[point]
		x := point.def
		if _, tracked := g.uses[x]; tracked {
			if _, seen := parent[x]; seen || x.Class != ir.PAUTO || n != x.Defn {
				return "invalid definition of a local pointer key or map"
			}
			parent[x] = *top
			*top = x
		}
		var drop *ir.Name
		switch n := n.(type) {
		case *ir.UnaryExpr:
			m, _ := n.X.(*ir.Name)
			if keys := tables[m]; keys != nil && keys.Drops[n] {
				if n.Op() != ir.OCLEAR || len(n.Init()) != 0 {
					return "invalid release of pointer-key map"
				}
				drop = m
			}
		case *ir.CallExpr:
			if borrowRuntimeCall(n) == "ownershipFree" && len(n.Args) != 0 {
				x, _ := n.Args[0].(*ir.Name)
				if _, tracked := g.uses[x]; tracked {
					if !x.Type().IsPtr() || !staticFree(n, x, x.Type().Elem().Size()) {
						return "invalid local pointer key release"
					}
					drop = x
				}
			}
		}
		if drop != nil {
			if drop != *top {
				return "local pointer key must outlive its map"
			}
			*top = parent[drop]
		}
		return ""
	})
	if problem != "" {
		return problem
	}
	for m, keys := range tables {
		for p, retained := range keys.Uses {
			if retained && !live(parent[m], p) && !keyRemoved(g, m, p) {
				return "local pointer key must outlive its map or be removed before release"
			}
		}
	}
	return ""
}

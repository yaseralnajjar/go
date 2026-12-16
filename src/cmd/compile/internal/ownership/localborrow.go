// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"slices"
)

// A local borrow retains the source pointer and its Go evaluation order.
// Each use borrows the original pointer-free slot. Neither binding owns storage.
func localBorrows(fn *ir.Func, joined map[*ir.Name]*joinedLoan) map[*ir.Name]ir.OwnershipLocalBorrow {
	var borrows map[*ir.Name]ir.OwnershipLocalBorrow
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.Curfn != fn || p.AutoTemp() || !p.Type().IsPtr() {
			continue
		}
		if plan := joined[p]; plan != nil {
			var slots map[*ir.AssignStmt]*ir.Name
			for as, src := range plan.sources {
				if scalar(src.root.Type()) {
					if slots == nil {
						slots = make(map[*ir.AssignStmt]*ir.Name)
					}
					slots[as] = src.root
				}
			}
			if slots != nil {
				if borrows == nil {
					borrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
				}
				borrows[p] = ir.OwnershipLocalBorrow{Def: plan.decl, Slots: slots}
			}
			continue
		}
		def, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != p {
			continue
		}
		addr, ok := def.Y.(*ir.AddrExpr)
		if !ok || len(addr.Init()) != 0 {
			continue
		}
		x, ok := addr.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() ||
			x.Type().HasShape() || fn.Type().HasShape() || !scalar(x.Type()) && !smallAggregate(x.Type()) {
			continue
		}
		if borrows == nil {
			borrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
		}
		borrows[p] = ir.OwnershipLocalBorrow{Def: def, Root: x}
	}
	if len(borrows) == 0 {
		return nil
	}

	// Check before lowering can replace a source use with a saved argument.
	// Capturing either name would take the borrow outside this proof.
	captured := make(map[*ir.Name]*ir.ClosureExpr)
	var visit func(n, parent, grand ir.Node)
	visit = func(n, parent, grand ir.Node) {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			// Unified IR passes a capture through each intervening literal.
			// Each function checks its own body, including its direct literals.
			for _, v := range n.Func.ClosureVars {
				root := v.Canonical()
				if captured[root] == nil {
					captured[root] = n
				}
			}
		case *ir.Name:
			if b, ok := borrows[n]; ok && b.Slots == nil && !localBorrowUse(n, b.Def, parent, grand) {
				at := parent
				if at == nil {
					at = n
				}
				reject(at, "local pointer borrow requires a dereference or a direct call argument")
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			visit(child, n, parent)
			return false
		})
	}
	for _, stmt := range fn.Body {
		visit(stmt, nil, nil)
	}
	for _, p := range fn.Dcl {
		b, ok := borrows[p]
		if !ok || b.Slots != nil {
			continue
		}
		lit := captured[p]
		if lit == nil {
			lit = captured[b.Root]
		}
		if lit != nil {
			if !scalar(b.Root.Type()) {
				reject(lit, "local pointer borrow and its aggregate root cannot be captured")
				continue
			}
			reject(lit, "local pointer borrow and its scalar root cannot be captured")
		}
	}
	return borrows
}

func localBorrowUse(p *ir.Name, def *ir.AssignStmt, parent, grand ir.Node) bool {
	switch n := parent.(type) {
	case *ir.AssignStmt:
		return n == def && n.X == p
	case *ir.Decl:
		return n.Op() == ir.ODCL && n.X == p
	case *ir.SelectorExpr:
		return n.Op() == ir.ODOTPTR && n.X == p && scalar(n.Type()) && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.StarExpr:
		return n.X == p && (grand == nil || grand.Op() != ir.OADDR)
	case *ir.CallExpr:
		return localBorrowCall(p, n, grand)
	}
	return false
}

func localBorrowCall(p *ir.Name, n *ir.CallExpr, grand ir.Node) bool {
	if n.GoDefer || len(n.Init()) != 0 || n.DeferAt != nil || n.RType != nil || len(n.KeepAlive) != 0 {
		return false
	}
	if d, ok := grand.(*ir.GoDeferStmt); ok && d.Call == n {
		return false
	}
	if n.Op() != ir.OCALLFUNC {
		return false
	}
	if n.Fun.Op() == ir.OMETHEXPR {
		// methodTarget checks the concrete receiver and signature.
		// Neither receiver nor arguments can escape in the result.
		return slices.Contains(n.Args, ir.Node(p))
	}
	f, ok := n.Fun.(*ir.Name)
	return ok && f.Class == ir.PFUNC && relaySource(n) == nil
}

// Save the expected root independently of the frame audit. For array
// projections also preserve the exact endpoints of the initial borrow.
func (c *checker) recordStackViews() {
	for p, l := range c.reborrows {
		if !view(p.Type()) {
			continue
		}
		def, ok := p.Defn.(*ir.AssignStmt)
		if !ok {
			// Tuple bindings have a separate post-escape audit.
			continue
		}
		if !l.root.Type().IsArray() {
			if c.frame != nil && c.frame[l.root] == nil {
				if c.localBorrows == nil {
					c.localBorrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
				}
				c.localBorrows[p] = ir.OwnershipLocalBorrow{Def: def, Root: l.root}
			}
			continue
		}
		if _, parent := frameViewBinding(def); parent != nil {
			// Only the first view takes the array's address.
			continue
		}
		slice, ok := def.Y.(*ir.SliceExpr)
		if !ok {
			reject(def, "array borrow requires a direct slice")
			continue
		}
		c.recordArrayView(p, l.root, def, slice)
	}
}

func (c *checker) recordArrayView(p, root *ir.Name, def *ir.AssignStmt, slice *ir.SliceExpr) {
	if c.localBorrows == nil {
		c.localBorrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
	}
	c.localBorrows[p] = ir.OwnershipLocalBorrow{Def: def, Root: root, View: ir.Copy(slice).(*ir.SliceExpr)}
}

func validArrayView(fn *ir.Func, p *ir.Name, b ir.OwnershipLocalBorrow) bool {
	root := b.Root
	if root.Curfn != fn || root.Class != ir.PAUTO && root.Class != ir.PPARAM || root.Esc() == ir.EscHeap ||
		p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.Esc() == ir.EscHeap || p.Defn != b.Def || b.Def.X != p {
		return false
	}
	v, ok := b.Def.Y.(*ir.SliceExpr)
	old := b.View
	if !ok || v.Op() != old.Op() || v.X != old.X || v.Low != old.Low || v.High != old.High || v.Max != old.Max {
		return false
	}
	addr, ok := v.X.(*ir.AddrExpr)
	return ok && addr.Op() == ir.OADDR && addr.X == root && len(addr.Init()) == 0
}

// CheckLocalBorrows verifies the frozen source identities after loop-variable
// transformation and escape analysis. ReassignOracle visits nested closures,
// so they share their outer function's oracle.
func CheckLocalBorrows(pkg *ir.Package) {
	if len(pkg.OwnershipLocalBorrows) == 0 {
		return
	}
	oracles := make(map[*ir.Func]*ir.ReassignOracle)
	var oracleFor func(*ir.Func) *ir.ReassignOracle
	oracleFor = func(fn *ir.Func) *ir.ReassignOracle {
		if o := oracles[fn]; o != nil {
			return o
		}
		if parent := fn.ClosureParent; parent != nil {
			oracleFor(parent)
			if o := oracles[fn]; o != nil {
				return o
			}
		}
		// Dead-local elimination can remove a literal without removing its
		// function from the package. Share only with literals this oracle
		// actually visits. A detached function starts its own tree.
		o := new(ir.ReassignOracle)
		o.Init(fn)
		oracles[fn] = o
		ir.VisitFuncAndClosures(fn, func(n ir.Node) {
			if lit, ok := n.(*ir.ClosureExpr); ok {
				oracles[lit.Func] = o
			}
		})
		return o
	}
	for _, fn := range pkg.Funcs {
		borrows := pkg.OwnershipLocalBorrows[fn]
		if len(borrows) == 0 {
			continue
		}
		oracle := oracleFor(fn)
		verified := 0
		for _, p := range fn.Dcl {
			b, ok := borrows[p]
			if !ok {
				continue
			}
			verified++
			if b.View != nil {
				if !validArrayView(fn, p, b) || oracle.Reassigned(p) {
					reject(b.Def, "array view requires the original projection of a fixed stack slot")
				}
				continue
			}
			if p.Type().IsSlice() {
				// The frame audit checked the source of each projection.
				// The original storage must remain valid throughout the call.
				root := b.Root
				def := stackSliceDef(root)
				if p.Curfn != fn || root.Curfn != fn || p.Defn != b.Def || b.Def.X != p ||
					p.Esc() == ir.EscHeap || root.Esc() == ir.EscHeap || oracle.Reassigned(p) ||
					!borrowedSliceParam(root) && (def == nil || def.Y.Esc() != ir.EscNone) {
					reject(b.Def, "local slice view requires a stable source")
				}
				continue
			}
			if b.Slots != nil {
				// Reassignment is intentional. The control-flow audit
				// checked which binding reaches each use. Escape analysis
				// must still keep every selected scalar on this stack.
				for as, root := range b.Slots {
					addr, ok := as.Y.(*ir.AddrExpr)
					if !ok || addr.X != root || as.X != p || p.Addrtaken() || p.Esc() == ir.EscHeap ||
						root.Class != ir.PAUTO || root.Curfn != fn || root.Esc() == ir.EscHeap {
						reject(as, "local pointer borrow requires a fixed stack slot")
					}
				}
				continue
			}
			if p.Addrtaken() || p.Esc() == ir.EscHeap || b.Root.Class != ir.PAUTO || b.Root.Esc() == ir.EscHeap {
				reject(b.Def, "local pointer borrow requires a fixed stack slot")
				continue
			}
			addr, ok := b.Def.Y.(*ir.AddrExpr)
			if !ok || addr.X != b.Root || b.Def.X != p || p.Defn != b.Def || oracle.Reassigned(p) {
				base.FatalfAt(b.Def.Pos(), "ownership: local pointer borrow %v lost its defining assignment", p)
			}
			if base.Flag.LowerM > 1 {
				base.WarnfAt(b.Def.Pos(), "ownership: verified local borrow %v of %v", p, b.Root)
			}
		}
		if verified != len(borrows) {
			base.FatalfAt(fn.Pos(), "ownership: missing local pointer borrow declaration in %v", fn)
		}
	}
}

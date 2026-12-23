// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// localPointerSource accepts only a direct address in this frame.
func localPointerSource(fn *ir.Func, def *ir.AssignStmt) (ir.OwnershipLocalBorrow, bool) {
	return localPointerBinding(fn, def, nil)
}

func directStackAddress(fn *ir.Func, def *ir.AssignStmt, addr *ir.AddrExpr) (ir.OwnershipLocalBorrow, bool) {
	// A concrete local has the same layout in every instantiation.
	// Keep shape-dependent storage out of the slot proof.
	x, ok := ir.OuterValue(addr.X).(*ir.Name)
	if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.AutoTemp() || x.IsClosureVar() ||
		x.Type().HasShape() || !scalar(x.Type()) && !smallAggregate(x.Type()) {
		return ir.OwnershipLocalBorrow{}, false
	}
	b := ir.OwnershipLocalBorrow{Def: def}
	if addr.X == x {
		b.Root = x
		return b, true
	}
	if !packageField(x.Type()) {
		return ir.OwnershipLocalBorrow{}, false
	}
	b.OwnershipSlotBorrow = stackRegion(addr.X, x)
	return b, b.Root != nil
}

// Keep the array interval for liveness and the offset within each
// possible element for checking simultaneous arguments. With x == nil
// the root must be an earlier pointer binding.
func stackRegion(part ir.Node, x *ir.Name) ir.OwnershipSlotBorrow {
	if !packageField(part.Type()) {
		return ir.OwnershipSlotBorrow{}
	}
	var step arrayStep
	l := projectedRange(part, x, &step)
	if l.root == nil || x != nil && l.root != x || l.lo < 0 || l.hi > whole(l.root).hi || l.hi-l.lo != part.Type().Size() {
		return ir.OwnershipSlotBorrow{}
	}
	slot := ir.OwnershipSlotBorrow{Root: l.root, Lo: l.lo, Hi: l.hi}
	if idx := step.index; idx != nil {
		if !stableOffset(idx.Index) || ir.Any(idx.Index, func(n ir.Node) bool {
			i, ok := n.(*ir.Name)
			return ok && (!i.Type().IsInteger() || i.Curfn != l.root.Curfn ||
				i.Class != ir.PAUTO && i.Class != ir.PPARAM || i.IsClosureVar() || i.AutoTemp() || i.Addrtaken())
		}) {
			return ir.OwnershipSlotBorrow{}
		}
		slot.Lo, slot.Hi = step.array.lo, step.array.hi
		slot.Site, slot.Index = idx, idx.Index
		slot.Stride, slot.Offset = idx.Type().Size(), l.lo-slot.Lo
	}
	return slot
}

func stackLoan(b ir.OwnershipSlotBorrow) loan {
	if b.Hi == 0 && b.Root != nil {
		return whole(b.Root)
	}
	return loan{root: b.Root, lo: b.Lo, hi: b.Hi, ranged: b.Index != nil}
}

// Prove the actual index at address selection. The suffix consists
// entirely of fixed field and element projections checked by stackRegion.
func (c *checker) localProjection(n ir.Node, b ir.OwnershipSlotBorrow) bool {
	want := loan{root: b.Root, lo: b.Lo, hi: b.Hi}
	if b.Index == nil {
		return c.borrow(n) == want
	}
	addr, ok := stackPointerOperand(n).(*ir.AddrExpr)
	if !ok {
		return false
	}
	var step arrayStep
	l := projectedRange(addr.X, stackPlaceRoot(addr.X), &step)
	idx := step.index
	if l.root == nil || idx == nil || idx != b.Site || idx.Index != b.Index || idx.Type().Size() != b.Stride ||
		l.lo-step.array.lo != b.Offset || c.place(idx.X) != want {
		return false
	}
	c.value(idx.Index)
	c.proveIndex(idx)
	return idx.Bounded()
}

// A pointer can borrow a stack address directly or through a copy,
// type conversion or projection. Translate each projection once,
// retaining its immediate source for verification after escape analysis.
func localPointerBinding(fn *ir.Func, def *ir.AssignStmt, borrows map[*ir.Name]ir.OwnershipLocalBorrow) (ir.OwnershipLocalBorrow, bool) {
	if v, ok := stackPointerOperand(def.Y).(*ir.AddrExpr); ok {
		if v.Op() != ir.OADDR || len(v.Init()) != 0 || v.Prealloc != nil ||
			!def.X.Type().IsPtr() || !types.Identical(v.X.Type(), def.X.Type().Elem()) {
			return ir.OwnershipLocalBorrow{}, false
		}
		if b, ok := directStackAddress(fn, def, v); ok || len(borrows) == 0 {
			return b, ok
		}
	}
	b := derivedPointer(fn, def.Y, borrows)
	if b.Root == nil || b.Source == def.X || !types.Identical(def.Y.Type(), def.X.Type()) {
		return ir.OwnershipLocalBorrow{}, false
	}
	b.Def = def
	return b, true
}

// A change of pointer name preserves the selected address. Strip only
// conversions that cannot evaluate other operands or change the pointee.
func stackPointerOperand(n ir.Node) ir.Node {
	for {
		v, ok := n.(*ir.ConvExpr)
		if !ok || v.Op() != ir.OCONVNOP || v.CheckPtr() || !bareConversion(v) ||
			!pointer(v.Type()) || !pointer(v.X.Type()) || !types.Identical(v.Type().Elem(), v.X.Type().Elem()) {
			return n
		}
		n = v.X
	}
}

// A call argument and a binding must resolve the same projection.
// Keep the immediate source so the escape audit can recheck every link.
func derivedPointer(fn *ir.Func, n ir.Node, borrows map[*ir.Name]ir.OwnershipLocalBorrow) ir.OwnershipLocalBorrow {
	var src *ir.Name
	var part ir.OwnershipSlotBorrow
	switch v := stackPointerOperand(n).(type) {
	case *ir.Name:
		src = v
	case *ir.AddrExpr:
		if v.Op() != ir.OADDR || len(v.Init()) != 0 || v.Prealloc != nil {
			return ir.OwnershipLocalBorrow{}
		}
		part = stackRegion(v.X, nil)
		src = part.Root
	default:
		return ir.OwnershipLocalBorrow{}
	}
	parent, ok := borrows[src]
	if !ok || src == nil || parent.Def == nil || parent.Def.X != src || parent.Root == nil || parent.Slots != nil || parent.View != nil ||
		src.Curfn != fn || src.Defn != parent.Def || src.IsClosureVar() || !src.Type().IsPtr() {
		return ir.OwnershipLocalBorrow{}
	}
	slot := parent.OwnershipSlotBorrow
	if part.Root != nil {
		slot = projectSlot(slot, part)
	}
	return ir.OwnershipLocalBorrow{Source: src, OwnershipSlotBorrow: slot}
}

// Translate from the immediate pointer into the original stack slot.
// A fixed suffix of an indexed binding advances within each possible
// element. A second variable index would require another stride.
func projectSlot(slot, part ir.OwnershipSlotBorrow) ir.OwnershipSlotBorrow {
	if part.Index != nil && slot.Index != nil {
		return ir.OwnershipSlotBorrow{}
	}
	l := stackLoan(part).relativeTo(stackLoan(slot))
	if l.hi <= l.lo {
		return ir.OwnershipSlotBorrow{}
	}
	slot.Lo, slot.Hi = l.lo, l.hi
	if part.Index != nil {
		slot.Site, slot.Index = part.Site, part.Index
		slot.Stride, slot.Offset = part.Stride, part.Offset
	} else if slot.Index != nil {
		slot.Offset += part.Lo
	}
	return slot
}

// A binding either selects an index here or inherits the address
// already evaluated at its source. In the latter case the checker
// must reproduce the region without evaluating that index again.
func (c *checker) validLocalBinding(n ir.Node, b ir.OwnershipLocalBorrow) bool {
	if b.Source == nil {
		return b.Hi == 0 || c.localProjection(n, b.OwnershipSlotBorrow)
	}
	if c.borrowRoots[b.Source] != b.Root {
		return false
	}
	if b.Index != nil && c.localBorrows[b.Source].Index == nil {
		return c.localProjection(n, b.OwnershipSlotBorrow)
	}
	return c.borrow(n) == stackLoan(b.OwnershipSlotBorrow)
}

// A local borrow retains the source pointer and its Go evaluation order.
// Each use borrows the original pointer-free slot. Neither binding owns storage.
func localBorrows(fn *ir.Func, joined map[*ir.Name]*joinedLoan) map[*ir.Name]ir.OwnershipLocalBorrow {
	var borrows map[*ir.Name]ir.OwnershipLocalBorrow
	for _, p := range fn.Dcl {
		if p.Class != ir.PAUTO || p.Curfn != fn || p.AutoTemp() || !p.Type().IsPtr() {
			continue
		}
		if plan := joined[p]; plan != nil {
			var slots map[*ir.AssignStmt]ir.OwnershipSlotBorrow
			for as, src := range plan.sources {
				if packageField(src.root.Type()) {
					if slots == nil {
						slots = make(map[*ir.AssignStmt]ir.OwnershipSlotBorrow)
					}
					slots[as] = joinedSlot(as.Y)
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
		b, ok := localPointerBinding(fn, def, borrows)
		if !ok {
			continue
		}
		if borrows == nil {
			borrows = make(map[*ir.Name]ir.OwnershipLocalBorrow)
		}
		borrows[p] = b
	}
	if len(borrows) == 0 {
		return nil
	}

	// Check before lowering can replace a source use with a saved argument.
	// Capturing either name would take the borrow outside this proof.
	captured := make(map[*ir.Name]*ir.ClosureExpr)
	var visit func(n, parent, grand ir.Node)
	visit = func(n, parent, grand ir.Node) {
		// The complete path to a scalar cannot expose an intermediate
		// aggregate. Use the same proof as closure captures, keeping
		// address-taking under the separate derivation rules.
		if parent == nil || parent.Op() != ir.OADDR {
			if b, ok := borrows[scalarBorrowRoot(n)]; ok && b.Slots == nil {
				return
			}
		}
		switch n := n.(type) {
		case *ir.AddrExpr, *ir.ConvExpr:
			// A direct argument can select the same stack location as
			// a named copy. A defer saves the address at registration.
			if call, ok := parent.(*ir.CallExpr); ok && slices.Contains(call.Args, n) &&
				(localBorrowCall(n, call, grand) || deferredStackArgument(n, call, grand)) &&
				derivedPointer(fn, n, borrows).Root != nil {
				return
			}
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
			if b, ok := borrows[n]; ok && b.Slots == nil &&
				!localBorrowUse(n, b.Def, parent, grand) && !deferredStackArgument(n, parent, grand) {
				at := parent
				if at == nil {
					at = n
				}
				reject(at, "local pointer borrow requires a dereference, a fixed local copy or a direct call argument")
			}
		}
		ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			// The binding check accounts for the complete RHS, including
			// the use of the source pointer in a field or array projection.
			if as, ok := n.(*ir.AssignStmt); ok && as.Y == child {
				dst, _ := as.X.(*ir.Name)
				if b := borrows[dst]; b.Def == as && b.Source != nil {
					return false
				}
			}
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

// A fixed local address remains valid through calls made on this
// frame's exit. Only a direct argument may outlive its lexical scope.
// deferCall checks the target, registration and overlapping arguments.
// The post-escape audit still requires the original stack binding.
func deferredStackArgument(p, parent, grand ir.Node) bool {
	d, ok := grand.(*ir.GoDeferStmt)
	if !ok || d.Op() != ir.ODEFER || d.DeferAt != nil || d.Call != parent {
		return false
	}
	call, ok := parent.(*ir.CallExpr)
	return ok && call.Op() == ir.OCALLFUNC && len(call.Init()) == 0 &&
		call.DeferAt == nil && call.RType == nil && len(call.KeepAlive) == 0 &&
		slices.Contains(call.Args, p) && relaySource(call) == nil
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

func localBorrowCall(p ir.Node, n *ir.CallExpr, grand ir.Node) bool {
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
		return slices.Contains(n.Args, p)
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
				c.localBorrows[p] = ir.OwnershipLocalBorrow{Def: def, OwnershipSlotBorrow: ir.OwnershipSlotBorrow{Root: l.root}}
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
	c.localBorrows[p] = ir.OwnershipLocalBorrow{Def: def, OwnershipSlotBorrow: ir.OwnershipSlotBorrow{Root: root}, View: ir.Copy(slice).(*ir.SliceExpr)}
}

func validArrayView(fn *ir.Func, p *ir.Name, b ir.OwnershipLocalBorrow) bool {
	root := b.Root
	if root.Curfn != fn || root.Class != ir.PAUTO && root.Class != ir.PPARAM || root.Esc() == ir.EscHeap ||
		p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.Esc() == ir.EscHeap || p.Defn != b.Def || b.Def.X != p {
		return false
	}
	if !sameProjection(b.Def.Y, b.View) {
		return false
	}
	addr, ok := b.View.X.(*ir.AddrExpr)
	return ok && addr.Op() == ir.OADDR && addr.X == root && len(addr.Init()) == 0
}

// CheckLocalBorrows verifies the frozen source identities after loop-variable
// transformation and escape analysis. ReassignOracle visits nested closures,
// so they share their outer function's oracle.
func CheckLocalBorrows(pkg *ir.Package) {
	checkCallTemps(pkg)
	for fn, windows := range pkg.OwnershipIntervals {
		if !intervalWindows(windows).verify(fn, pkg.OwnershipSummaries[fn].View) {
			reject(fn, "slice interval changed after ownership checking")
		}
	}
	for fn, cursors := range pkg.OwnershipCursors {
		if !verifyCursors(fn, cursors) {
			reject(fn, "local slice cursor changed after ownership checking")
		}
	}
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
				if !validArrayView(fn, p, b) || oracle.Reassigned(p) && pkg.OwnershipCursors[fn][p].Def != b.Def {
					reject(b.Def, "array view requires the original projection of a fixed stack slot")
				}
				continue
			}
			if p.Type().IsSlice() {
				// The frame audit checked the source of each projection.
				// For a growing local it also checked each storage generation.
				root := b.Root
				def := stackSliceDef(root)
				if p.Curfn != fn || root.Curfn != fn || p.Defn != b.Def || b.Def.X != p ||
					p.Esc() == ir.EscHeap || root.Esc() == ir.EscHeap || oracle.Reassigned(p) && pkg.OwnershipCursors[fn][p].Def != b.Def ||
					!borrowedStorage(root, true) && !zeroSliceLocal(root) && (def == nil || def.Y.Esc() != ir.EscNone) {
					reject(b.Def, "local slice view requires a stable source")
				}
				continue
			}
			if b.Slots != nil {
				// Reassignment is intentional. The control-flow audit
				// checked which binding reaches each use. Escape analysis
				// must still keep every selected region on this stack.
				for as, slot := range b.Slots {
					root := slot.Root
					if root == nil || joinedSlot(as.Y) != slot || as.X != p || p.Addrtaken() || p.Esc() == ir.EscHeap ||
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
			source, ok := localPointerBinding(fn, b.Def, borrows)
			if !ok || source.Source != b.Source || source.OwnershipSlotBorrow != b.OwnershipSlotBorrow ||
				b.Def.X != p || p.Defn != b.Def || oracle.Reassigned(p) {
				reject(b.Def, "local pointer borrow requires the original stack location")
				continue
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

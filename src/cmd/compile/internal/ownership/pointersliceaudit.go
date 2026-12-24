// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Recover the transfer from the lowered assignment. A pointer append is
// valid only as a self-append using the original storage record.
func pointerAppend(fn *ir.Func, as *ir.AssignStmt, record *ir.Name) ir.Nodes {
	if fn == nil || record == nil || record.Curfn != fn || !record.AutoTemp() || as == nil || len(as.Init()) != 0 || as.Def {
		return nil
	}
	s, ok := as.X.(*ir.Name)
	call, called := as.Y.(*ir.CallExpr)
	if !ok || s.Curfn != fn || !pointerSlice(s.Type()) || !called || call.Op() != ir.OAPPEND || call.IsDDD ||
		len(call.Init()) != 0 || len(call.Args) < 2 || call.Args[0] != s || !types.Identical(call.Type(), s.Type()) {
		return nil
	}
	if typecheck.Target.OwnershipAppends[call] != record {
		return nil
	}
	args := call.Args[1:]
	seen := make(map[*ir.Name]bool)
	for _, v := range args {
		p, named := v.(*ir.Name)
		if !named || p.Curfn != fn || p.Class != ir.PAUTO || p.Addrtaken() || p.IsClosureVar() || len(p.Init()) != 0 ||
			!types.Identical(p.Type(), s.Type().Elem()) || seen[p] || len(args) > 1 && p.AutoTemp() {
			return nil
		}
		seen[p] = true
	}
	return args
}

func clearedPointer(n ir.Node, src *ir.Name) bool {
	as, ok := n.(*ir.AssignStmt)
	return ok && as != nil && src != nil && as.X == src && as.Y != nil && plainNil(as.Y) && len(as.Init()) == 0
}

// An unnamed element must come from the immediately preceding allocation
// or checked factory. A literal has one intervening initialization store.
// A fallible factory has one intervening guard. Neither may be bypassed.
func checkedElementSource(f *forwardFlow, point *flowPoint, src *ir.Name) bool {
	previous := func() ir.Node {
		if len(point.pred) != 1 {
			return nil
		}
		point = point.pred[0]
		return f.stmt[point]
	}
	prev := previous()
	if guard, ok := prev.(*ir.IfStmt); ok {
		as, ok := previous().(*ir.AssignStmt)
		return ok && as.X == src && len(as.Init()) == 0 && checkedAcquisition(ir.NewBlockStmt(as.Pos(), ir.Nodes{as, guard})) && elementFactory(as.Y, src.Type())
	}
	as, ok := prev.(*ir.AssignStmt)
	if !ok || len(as.Init()) != 0 {
		return false
	}
	if as.X == src {
		return elementAllocation(as.Y, src.Type()) || elementFactory(as.Y, src.Type())
	}
	dst, ok := as.X.(*ir.StarExpr)
	v, named := as.Y.(*ir.Name)
	if !ok || dst.X != src || !named || !v.AutoTemp() || v.Curfn != src.Curfn ||
		!types.Identical(v.Type(), src.Type().Elem()) || !smallAggregate(v.Type()) {
		return false
	}
	alloc, ok := previous().(*ir.AssignStmt)
	if !ok || alloc.X != src || len(alloc.Init()) != 0 || !elementAllocation(alloc.Y, src.Type()) {
		return false
	}
	eval, ok := previous().(*ir.AssignStmt)
	return ok && eval.X == v && len(eval.Init()) == 0 && eval.Y != nil && types.Identical(eval.Y.Type(), v.Type())
}

func elementAllocation(n ir.Node, typ *types.Type) bool {
	if borrowRuntimeCall(n) != "ownershipAlloc" || len(n.Init()) != 0 || !types.Identical(n.Type(), typ) {
		return false
	}
	args := n.(*ir.CallExpr).Args
	return len(args) == 1 && bound(args[0], -1) == typ.Elem().Size()
}

func elementFactory(n ir.Node, typ *types.Type) bool {
	call, ok := n.(*ir.CallExpr)
	return ok && types.Identical(call.Type(), typ) && freshPointerCall(call, true)
}

// A replacement takes a fresh result, a moved slot or the success edge
// of a fallible factory. For the latter, reconstruct the acquisition
// and its guard from the unique predecessors of the store.
func checkedPointerStore(fn *ir.Func, f *forwardFlow, p *flowPoint, next ir.Node, storage map[*ir.Name]*ir.Name) bool {
	call := f.stmt[p].(*ir.CallExpr)
	a := call.Args
	if len(call.Init()) != 0 || len(a) != 4 {
		return false
	}
	s, ok := a[0].(*ir.Name)
	if !ok || storage[s] == nil || !pointerSlice(s.Type()) || a[1].Type() != types.Types[types.TINT] ||
		!types.Identical(a[2].Type(), s.Type().Elem()) || bound(a[3], -1) != s.Type().Elem().Elem().Size() {
		return false
	}
	if src, ok := a[2].(*ir.Name); ok {
		if src.Curfn != fn || src.Class != ir.PAUTO {
			return false
		}
		if src.AutoTemp() {
			if clearedPointer(next, src) {
				return checkedReceiveStore(f, p, src)
			}
			return checkedElementSource(f, p, src)
		}
		return clearedPointer(next, src)
	}
	typ := s.Type().Elem()
	return elementAllocation(a[2], typ) || elementFactory(a[2], typ)
}

// An early drain may cover only a suffix. The immediately following
// assignment must keep the complementary prefix of that same array.
func pointerCut(fn *ir.Func, f *forwardFlow, p *flowPoint, next ir.Node) ir.Node {
	call := f.stmt[p].(*ir.CallExpr)
	if !plainRuntimeCall(call, "ownershipDropPointers", 2) || len(p.pred) != 1 {
		return nil
	}
	tail, ok := call.Args[0].(*ir.SliceExpr)
	if !ok || tail.Op() != ir.OSLICE || !tail.Bounded() || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 {
		return nil
	}
	s, ok := tail.X.(*ir.Name)
	cut, local := tail.Low.(*ir.Name)
	save, saved := f.stmt[p.pred[0]].(*ir.AssignStmt)
	if !ok || !pointerSlice(s.Type()) || bound(call.Args[1], -1) != s.Type().Elem().Elem().Size() ||
		!local || !cut.AutoTemp() || cut.Curfn != fn || !saved || save.X != cut || len(save.Init()) != 0 || save.Y == nil || len(save.Y.Init()) != 0 ||
		bound(save.Y, -1) < 0 && !fromEnd(save.Y, s, maxOwnedBytes) {
		return nil
	}
	as, ok := next.(*ir.AssignStmt)
	if !ok || as.X != s || as.Def || len(as.Init()) != 0 {
		return nil
	}
	head, ok := as.Y.(*ir.SliceExpr)
	if ok && head.Op() == ir.OSLICE && head.Bounded() && head.X == s && head.High == cut && head.Max == nil &&
		len(head.Init()) == 0 && (head.Low == nil || integerLiteral(head.Low, 0)) {
		return save.Y
	}
	return nil
}

// A mixed allocation frame initializes the record in the declaration
// itself. Other locals initialize it immediately after the declaration.
func initialRecord(as *ir.AssignStmt, record *ir.Name, next ir.Node) bool {
	init := as.Init()
	if len(init) > 0 && !declarationsOnly(init) {
		next = init[len(init)-1]
		if !declarationsOnly(init[:len(init)-1]) {
			return false
		}
	}
	zero, ok := next.(*ir.AssignStmt)
	return ok && !zero.Def && zero.X == record && zero.Y == nil && len(zero.Init()) == 0
}

// A prefix keeps the original base. Growth must update this exact
// allocation record, even if the old array was still on the stack.
func preservesRecord(as *ir.AssignStmt, s, record *ir.Name) bool {
	// The graph checks as.Init separately, including unwind edges.
	if as.Def {
		return false
	}
	if selfAppend(as, s) {
		call := as.Y.(*ir.CallExpr)
		return len(call.Init()) == 0 && typecheck.Target.OwnershipAppends[call] == record
	}
	v, ok := as.Y.(*ir.SliceExpr)
	return ok && v.Op() == ir.OSLICE && v.X == s && len(v.Init()) == 0 && v.Bounded() &&
		(v.Low == nil || integerLiteral(v.Low, 0)) && v.Max == nil
}

// Reconstruct the lexical drop order from the lowered control flow. The
// pointer array and its elements form a single obligation at every join.
// String arrays own only their headers. verifySnapshots checks the bytes.
// Verify each paired operation without relying on the emitter's heap list.
func verifyHeaderSlices(fn *ir.Func, storage map[*ir.Name]*ir.Name, takes pointerTakes, early map[ir.Node]*ir.Name) string {
	var records map[*ir.Name]*ir.Name
	var private ir.NameSet
	for drop, x := range early {
		if view(x.Type()) {
			if storage[x] == nil || sliceRelease(drop) != storage[x] || private.Has(x) {
				return "invalid local backing release"
			}
			private.Add(x)
		}
	}
	for x, record := range storage {
		if !ownsElements(x.Type()) && !stringList(x.Type()) && !private.Has(x) {
			continue
		}
		if record == nil || records[record] != nil || record.Curfn != fn || !record.AutoTemp() {
			return "invalid backing record"
		}
		if records == nil {
			records = make(map[*ir.Name]*ir.Name)
		}
		records[record] = x
	}
	if !validRowUses(fn, storage) {
		return "invalid row use"
	}
	if len(records) == 0 && len(takes) != 0 {
		return "missing pointer slice backing record"
	}
	if len(records) == 0 {
		return ""
	}
	g := newForwardGraph()
	f := g.forward
	for _, s := range records {
		g.uses[s] = nil
	}
	// Discover aliases from the actual bindings, independently of
	// the checker's loan table. Observe their uses after lowering.
	aliases := make(map[*ir.Name]bool)
	ir.VisitList(fn.Body, func(n ir.Node) {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return
		}
		q, ok := as.X.(*ir.Name)
		if !ok || q.AutoTemp() || ir.IsBlank(q) {
			return
		}
		if root, _ := elementSource(as.Y); storage[root] != nil {
			aliases[q] = true
			g.uses[q] = nil
		}
	})
	entry := g.guardedBody(fn, new(flowPoint))
	if !g.valid {
		return "unknown control flow"
	}
	for q := range aliases {
		if !validElementUses(g, entry, q) {
			return "replacement crosses a live element borrow"
		}
	}
	order := make(dropOrder)
	// Pairs must be adjacent and have no alternative way to enter their
	// second operation. Each release drains elements before the array.
	following := func(p *flowPoint) ir.Node {
		if len(f.next[p]) == 1 && len(f.next[p][0].pred) == 1 {
			return f.stmt[f.next[p][0]]
		}
		return nil
	}
	var cuts map[*ir.Name]map[*flowPoint]ir.Node
	recordCut := func(root *ir.Name, p *flowPoint, split ir.Node) {
		if cuts == nil {
			cuts = make(map[*ir.Name]map[*flowPoint]ir.Node)
		}
		if cuts[root] == nil {
			cuts[root] = make(map[*flowPoint]ir.Node)
		}
		cuts[root][p] = split
	}
	problem := verifyObligationsFunc(f, entry, "outstanding slice at exit", dropState.equal, func(p *flowPoint, live *dropState) string {
		node := f.stmt[p]
		if as, ok := node.(*ir.AssignStmt); ok {
			if borrowRuntimeCall(as.Y) == "ownershipTakePointer" && (takes[as] == nil || takes[as] != following(p)) {
				return "unpaired element transfer"
			}
			s, _ := as.X.(*ir.Name)
			if record := storage[s]; record != nil && records[record] == s {
				list := stringList(s.Type())
				if private.Has(s) {
					if privateSliceDecl(as, s) {
						if !live.push(order, s) || !initialRecord(as, record, following(p)) {
							return "invalid local backing acquisition"
						}
					} else if call := sliceMoveCall(as); call != nil {
						if !validSliceMove(as, call, storage) {
							return "invalid backing transfer"
						}
					} else if !preservesRecord(as, s, record) {
						return "invalid local backing update"
					}
				} else if list && listDefinition(as, s) || !list && emptyPointerSlice(as, s) {
					if list && !freshList(as) {
						return "invalid initial list storage"
					}
					next, _ := following(p).(*ir.AssignStmt)
					if !live.push(order, s) || next == nil || next.X != record || next.Y != nil || len(next.Init()) != 0 {
						return "invalid acquisition"
					}
				} else if list {
					if !validListAppend(as, s, record) {
						return "invalid string append"
					}
				} else if rowSlice(s.Type()) {
					call, _ := as.Y.(*ir.CallExpr)
					if as.Def || len(as.Init()) != 0 || !verifiedRowAppend(call, record) || call.Args[0] != s {
						return "invalid row transfer"
					}
				} else if _, cut := as.Y.(*ir.SliceExpr); cut {
					if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
						load := takes.valid(fn, f, p)
						if load == nil {
							return "missing suffix release"
						}
						delete(takes, load)
						recordCut(s, p, as.Y.(*ir.SliceExpr).High)
					}
				} else {
					args := pointerAppend(fn, as, record)
					if len(args) == 0 {
						return "invalid append transfer"
					}
					// Every transferred slot must be cleared before control
					// can branch, rejoin, panic or release the backing array.
					at := p
					for _, v := range args {
						src := v.(*ir.Name)
						if !clearedPointer(following(at), src) || src.AutoTemp() && !checkedElementSource(f, p, src) {
							return "invalid append transfer"
						}
						at = f.next[at][0]
					}
				}
			}
		}
		for _, use := range p.uses {
			root := use.root
			if aliases[root] {
				continue // checked at the source and by validElementUses
			}
			if !live.contains(order, root) {
				return "use outside lifetime"
			}
		}
		if node == nil {
			return ""
		}
		switch borrowRuntimeCall(node) {
		case "ownershipSwapPointers":
			args := node.(*ir.CallExpr).Args
			if len(args) != 3 || len(node.Init()) != 0 {
				return "invalid pointer swap"
			}
			s, ok := args[0].(*ir.Name)
			if !ok || storage[s] == nil || records[storage[s]] != s {
				return "missing pointer swap owner"
			}
			// Ask the independent length pass to check both indices.
			recordCut(s, p, nil)
		case "ownershipReplacePointer":
			if !checkedPointerStore(fn, f, p, following(p), storage) {
				return "invalid pointer replacement"
			}
		case "ownershipDropRows", "ownershipDropPointers":
			args := node.(*ir.CallExpr).Args
			next := following(p)
			if high := pointerCut(fn, f, p, next); high != nil {
				root := next.(*ir.AssignStmt).X.(*ir.Name)
				if storage[root] == nil {
					return "invalid element release"
				}
				recordCut(root, p, high)
				return ""
			}
			if len(args) != 2 {
				return "invalid element release"
			}
			s, _ := args[0].(*ir.Name)
			if s == nil || !ownsElements(s.Type()) || !elementRelease(node, s) || !live.release(order, s, early[node]) ||
				next == nil || sliceRelease(next) != storage[s] {
				return "invalid element release"
			}
		}
		if owner := records[sliceRelease(node)]; owner != nil {
			if !ownsElements(owner.Type()) {
				if !live.release(order, owner, early[node]) {
					return "unexpected backing release"
				}
			} else if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != elementDestructor(owner.Type()) {
				return "unpaired backing release"
			}
		}
		return ""
	})
	if problem != "" {
		return problem
	}
	if len(takes) != 0 {
		return "unverified element transfer"
	}
	for s, points := range cuts {
		if !validPointerCuts(f, entry, s, points) {
			return "element operation outside initialized length"
		}
	}
	return ""
}

func elementSource(n ir.Node) (*ir.Name, ir.Node) {
	if idx, ok := n.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX {
		if s, ok := idx.X.(*ir.Name); ok && pointerSlice(s.Type()) {
			return s, idx.Index
		}
	}
	return nil, nil
}

// Follow each initialized element through the lowered graph. A new
// binding starts a fresh generation, even if it selects the same slot.
// Losing the element is harmless until a use reaches that invalidation.
// The separate obligation check requires a live slice at every load.
func validElementUses(g *flowGraph, entry *flowPoint, q *ir.Name) bool {
	type state struct {
		slice *ir.Name
		index ir.Node
	}
	f := g.forward
	return checkFlowStates(f, entry, state{}, func(p *flowPoint, v state) (state, bool) {
		n := f.stmt[p]
		if as, ok := n.(*ir.AssignStmt); ok && as.X == q {
			v.slice, v.index = elementSource(as.Y)
		} else if v.slice == nil {
			for _, use := range p.uses {
				if use.root == q {
					return v, false
				}
			}
		} else if invalidatesElement(n, v.slice, v.index) {
			v.slice, v.index = nil, nil
		}
		return v, true
	})
}

// Appending can move the backing array but leaves its objects intact.
// A release, replacement or in-place overwrite retires the old value.
func invalidatesElement(n ir.Node, s *ir.Name, index ir.Node) bool {
	// Reconstruct slot sets from the lowered expressions. No byte
	// offsets or access classifications from the loan pass are needed.
	overlaps := func(other ir.Node) bool {
		if index == nil || other == nil {
			return true
		}
		lo, hi := indexSpan(index)
		first, last := indexSpan(other)
		return lo <= last && first <= hi
	}
	var dst, i ir.Node
	switch borrowRuntimeCall(n) {
	case "ownershipDropPointers":
		args := n.(*ir.CallExpr).Args
		if len(args) != 2 || args[0] == s {
			return true
		}
		tail, ok := args[0].(*ir.SliceExpr)
		return ok && tail.X == s
	case "ownershipSwapPointers":
		args := n.(*ir.CallExpr).Args
		if len(args) != 3 {
			return true
		}
		if args[0] != s {
			return false
		}
		return overlaps(args[1]) || overlaps(args[2])
	case "ownershipReplacePointer":
		args := n.(*ir.CallExpr).Args
		if len(args) != 4 {
			return true
		}
		dst, i = args[0], args[1]
	default:
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return false
		}
		if prefixTarget(as) == s {
			return true
		}
		deref, ok := as.X.(*ir.StarExpr)
		if !ok {
			return false
		}
		dst, i = elementSource(deref.X)
	}
	return dst == s && overlaps(i)
}

// Check the actual number of initialized slots, independently of the
// source checker's extent stack and the Bounded flags. A join keeps the
// weaker lower bound. A loop that can shorten this slice starts each
// iteration with only facts guaranteed by its own condition.
func validPointerCuts(f *forwardFlow, entry *flowPoint, s *ir.Name, cuts map[*flowPoint]ir.Node) bool {
	return sliceLengths{cuts: cuts}.minimum(f, entry, s) != nil
}

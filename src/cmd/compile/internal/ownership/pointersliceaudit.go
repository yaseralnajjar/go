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
func pointerAppend(fn *ir.Func, as *ir.AssignStmt, record *ir.Name) *ir.Name {
	if fn == nil || record == nil || record.Curfn != fn || !record.AutoTemp() || as == nil || len(as.Init()) != 0 || as.Def {
		return nil
	}
	s, ok := as.X.(*ir.Name)
	call, called := as.Y.(*ir.CallExpr)
	if !ok || s.Curfn != fn || !pointerSlice(s.Type()) || !called || call.Op() != ir.OAPPEND || call.IsDDD ||
		len(call.Init()) != 0 || len(call.Args) != 2 || call.Args[0] != s || !types.Identical(call.Type(), s.Type()) {
		return nil
	}
	p, named := call.Args[1].(*ir.Name)
	if !named || p.Curfn != fn || p.Class != ir.PAUTO || !types.Identical(p.Type(), s.Type().Elem()) ||
		typecheck.Target.OwnershipAppends[call] != record {
		return nil
	}
	return p
}

func clearedPointer(n ir.Node, src *ir.Name) bool {
	as, ok := n.(*ir.AssignStmt)
	return ok && as != nil && src != nil && as.X == src && as.Y != nil && ir.IsNil(as.Y) && len(as.Init()) == 0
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
		!types.Identical(v.Type(), src.Type().Elem()) || !aggregateArgument(v.Type()) {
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
func checkedPointerCut(fn *ir.Func, f *forwardFlow, p *flowPoint, next ir.Node, storage map[*ir.Name]*ir.Name) bool {
	call := f.stmt[p].(*ir.CallExpr)
	if len(call.Args) != 2 || len(call.Init()) != 0 || len(p.pred) != 1 {
		return false
	}
	tail, ok := call.Args[0].(*ir.SliceExpr)
	if !ok || tail.Op() != ir.OSLICE || !tail.Bounded() || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 {
		return false
	}
	s, ok := tail.X.(*ir.Name)
	cut, local := tail.Low.(*ir.Name)
	save, saved := f.stmt[p.pred[0]].(*ir.AssignStmt)
	if !ok || storage[s] == nil || !pointerSlice(s.Type()) || bound(call.Args[1], -1) != s.Type().Elem().Elem().Size() ||
		!local || !cut.AutoTemp() || cut.Curfn != fn || !saved || save.X != cut || len(save.Init()) != 0 || save.Y == nil || len(save.Y.Init()) != 0 ||
		bound(save.Y, -1) < 0 && !fromEnd(save.Y, s, maxOwnedBytes) {
		return false
	}
	as, ok := next.(*ir.AssignStmt)
	if !ok || as.X != s || as.Def || len(as.Init()) != 0 {
		return false
	}
	head, ok := as.Y.(*ir.SliceExpr)
	return ok && head.Op() == ir.OSLICE && head.Bounded() && head.X == s && head.High == cut && head.Max == nil &&
		len(head.Init()) == 0 && (head.Low == nil || integerLiteral(head.Low, 0))
}

// Reconstruct the lexical drop order from the lowered control flow. The
// pointer array and its elements form a single obligation at every join.
// Verify each paired operation without relying on the emitter's heap list.
func verifyPointerSlices(fn *ir.Func, storage map[*ir.Name]*ir.Name) string {
	var records map[*ir.Name]*ir.Name
	for x, record := range storage {
		if !pointerSlice(x.Type()) {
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
	if len(records) == 0 {
		return ""
	}
	f := forwardFlow{stmt: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
	g := flowGraph{valid: true, uses: make(map[*ir.Name][]*flowPoint), forward: &f}
	for _, s := range records {
		g.uses[s] = nil
	}
	// Discover aliases from the actual bindings, independently of
	// the checker's loan table. Observe their uses after lowering.
	type element struct {
		slice *ir.Name
		index int64
	}
	aliases := make(map[*ir.Name]element)
	for _, q := range fn.Dcl {
		def, ok := q.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != q {
			continue
		}
		idx, ok := def.Y.(*ir.IndexExpr)
		if !ok || idx.Op() != ir.OINDEX {
			continue
		}
		s, ok := idx.X.(*ir.Name)
		if !ok || storage[s] == nil || !pointerSlice(s.Type()) {
			continue
		}
		g.uses[q] = nil
		aliases[q] = element{s, bound(idx.Index, -1)}
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid {
		return "unknown control flow"
	}
	for q, e := range aliases {
		conflict := false
		g.liveOut(q, func(p *flowPoint) {
			n := f.stmt[p]
			var dst, index ir.Node
			if borrowRuntimeCall(n) == "ownershipDropPointers" {
				args := n.(*ir.CallExpr).Args
				if len(args) == 2 {
					if tail, ok := args[0].(*ir.SliceExpr); ok && tail.X == e.slice {
						conflict = true
					}
				}
			} else if borrowRuntimeCall(n) == "ownershipReplacePointer" {
				args := n.(*ir.CallExpr).Args
				if len(args) != 4 {
					conflict = true
					return
				}
				dst, index = args[0], args[1]
			} else if as, ok := n.(*ir.AssignStmt); ok {
				if deref, ok := as.X.(*ir.StarExpr); ok {
					if idx, ok := deref.X.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX {
						dst, index = idx.X, idx.Index
					}
				}
			}
			if dst == e.slice {
				i := bound(index, -1)
				if i < 0 || e.index < 0 || i == e.index {
					conflict = true
				}
			}
		})
		if conflict {
			return "replacement crosses a live element borrow"
		}
	}
	parent := make(map[*ir.Name]*ir.Name)
	// Pairs must be adjacent and have no alternative way to enter their
	// second operation. Each release drains elements before the array.
	following := func(p *flowPoint) ir.Node {
		if len(f.next[p]) == 1 && len(f.next[p][0].pred) == 1 {
			return f.stmt[f.next[p][0]]
		}
		return nil
	}
	type state struct{ top *ir.Name }
	var cuts map[*ir.Name]map[*flowPoint]ir.Node
	problem := verifyObligations(&f, entry, "outstanding pointer slice at exit", func(p *flowPoint, live *state) string {
		node := f.stmt[p]
		if as, ok := node.(*ir.AssignStmt); ok {
			s, _ := as.X.(*ir.Name)
			if record := storage[s]; record != nil && records[record] == s {
				if emptyPointerSlice(as, s) {
					next, _ := following(p).(*ir.AssignStmt)
					if _, seen := parent[s]; seen || next == nil || next.X != record || next.Y != nil || len(next.Init()) != 0 {
						return "invalid acquisition"
					}
					parent[s] = live.top
					live.top = s
				} else if _, cut := as.Y.(*ir.SliceExpr); cut {
					if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
						return "missing suffix release"
					}
				} else {
					src := pointerAppend(fn, as, record)
					if !clearedPointer(following(p), src) || src.AutoTemp() && !checkedElementSource(&f, p, src) {
						return "invalid append transfer"
					}
				}
			}
		}
		for _, use := range p.uses {
			root := use.root
			if e, ok := aliases[root]; ok {
				root = e.slice
			}
			for s := live.top; s != root; s = parent[s] {
				if s == nil {
					return "use outside lifetime"
				}
			}
		}
		if node == nil {
			return ""
		}
		switch borrowRuntimeCall(node) {
		case "ownershipReplacePointer":
			if !checkedPointerStore(fn, &f, p, following(p), storage) {
				return "invalid pointer replacement"
			}
		case "ownershipDropPointers":
			args := node.(*ir.CallExpr).Args
			s := live.top
			next := following(p)
			if checkedPointerCut(fn, &f, p, next, storage) {
				root := next.(*ir.AssignStmt).X.(*ir.Name)
				if cuts == nil {
					cuts = make(map[*ir.Name]map[*flowPoint]ir.Node)
				}
				if cuts[root] == nil {
					cuts[root] = make(map[*flowPoint]ir.Node)
				}
				cuts[root][p] = f.stmt[p.pred[0]].(*ir.AssignStmt).Y
				return ""
			}
			if s == nil || len(args) != 2 || args[0] != s || bound(args[1], -1) != s.Type().Elem().Elem().Size() || len(node.Init()) != 0 ||
				next == nil || sliceRelease(next) != storage[s] {
				return "invalid element release"
			}
			live.top = parent[s]
		}
		if record := sliceRelease(node); records[record] != nil {
			if len(p.pred) != 1 || borrowRuntimeCall(f.stmt[p.pred[0]]) != "ownershipDropPointers" {
				return "unpaired backing release"
			}
		}
		return ""
	})
	if problem != "" {
		return problem
	}
	for s, points := range cuts {
		if !validPointerCuts(&f, entry, s, points) {
			return "suffix release outside initialized length"
		}
	}
	return ""
}

// Check the actual number of initialized slots, independently of the
// source checker's extent stack and the Bounded flags. A join keeps the
// weaker lower bound. A loop that can shorten this slice starts each
// iteration with only facts guaranteed by its own condition.
func validPointerCuts(f *forwardFlow, entry *flowPoint, s *ir.Name, cuts map[*flowPoint]ir.Node) bool {
	lower := map[*flowPoint]int64{entry: 0}
	work := []*flowPoint{entry}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		length := lower[p]
		if split := cuts[p]; split != nil {
			if keep := bound(split, -1); keep >= 0 && keep <= length {
				length = keep
			} else if fromEnd(split, s, length) {
				length -= bound(split.(*ir.BinaryExpr).Y, -1)
			} else {
				return false
			}
		}
		var cond ir.Node
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			if n.X == s {
				if emptyPointerSlice(n, s) {
					length = 0
				} else if n.Y.Op() == ir.OAPPEND && length < maxOwnedBytes {
					length++
				}
			}
		case *ir.IfStmt:
			cond = n.Cond
		case *ir.ForStmt, *ir.RangeStmt:
			if ir.Any(n, func(x ir.Node) bool { return prefixTarget(x) == s }) {
				length = 0
			}
			if loop, ok := n.(*ir.ForStmt); ok {
				cond = loop.Cond
			}
		}
		for i, next := range f.next[p] {
			out := length
			// flowGraph records the true edge of if and for first.
			edgeComparisons(cond, i == 0, func(n *ir.BinaryExpr, truth bool) {
				if x, yes, no := lengthBounds(n); x == s {
					if truth {
						out = max(out, yes)
					} else {
						out = max(out, no)
					}
				}
			})
			if old, seen := lower[next]; !seen || old > out {
				lower[next] = out
				work = append(work, next)
			}
		}
	}
	return true
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Identity flows in both directions across copies and publications.
// Keep this graph separate from the directed value flow used for range
// proofs. Storing a snapshot in another cell does not add that cell's
// other producers to the first cell.
type versionIdentity struct {
	links    []*versionIdentity
	observed bool
	layout   *types.Type
	seen     bool
}

func (v *versionIdentity) link(other *versionIdentity) {
	v.links = append(v.links, other)
	other.links = append(other.links, v)
}

func (v *versionIdentity) plan(x *ir.Name, payload *types.Type) bool {
	if v.seen {
		return true
	}
	family := []*versionIdentity{v}
	v.seen = true
	observed := false
	for i := 0; i < len(family); i++ {
		s := family[i]
		observed = observed || s.observed
		for _, next := range s.links {
			if !next.seen {
				next.seen = true
				family = append(family, next)
			}
		}
	}
	if !observed {
		return true
	}
	layout := types.NewStruct([]*types.Field{
		types.NewField(x.Pos(), typecheck.Lookup("Payload"), payload),
		types.NewField(x.Pos(), typecheck.Lookup("Identity"), types.Types[types.TINT]),
	})
	types.CalcSize(layout)
	if !packageField(layout) || payload.Size() == 0 {
		reject(x, "snapshot identity requires a non-empty snapshot with room for its identity")
		return false
	}
	for _, s := range family {
		s.layout = layout
	}
	return true
}

func versionPart(n ir.Node, index int) ir.Node {
	field := n.Type().Field(index)
	return typecheck.Expr(ir.NewSelectorExpr(n.Pos(), ir.OXDOT, n, field.Sym))
}

func (p *publicationPlan) wrap(source, value ir.Node, layout *types.Type) ir.Node {
	if layout == nil {
		return value
	}
	pos := source.Pos()
	idx := p.ids[source]
	id := typecheck.DefaultLit(typecheck.Expr(idx.ordinal(pos)), types.Types[types.TINT])
	if !idx.matches(id) {
		reject(source, "cannot verify snapshot identity ordinal")
	}
	elts := ir.Nodes{ir.NewStructKeyExpr(pos, layout.Field(0), value), ir.NewStructKeyExpr(pos, layout.Field(1), id)}
	return typecheck.Expr(ir.NewCompLitExpr(pos, ir.OCOMPLIT, layout, elts))
}

// A fresh allocation in an observed family needs a distinct identity
// for each possible execution. Reserve non-overlapping intervals in
// source order, including skipped branches. No global counter, machine
// address or scheduler slot is used. Re-publication copies the original
// ordinal, even after an intervening replacement.
func (p *publicationPlan) identities(main *ir.Func, workers workerRoots, order []*ir.Name, cycles map[*ir.RangeStmt]taskSchedule) bool {
	for _, s := range p.slots {
		// Slot copies already record both directions.
		for _, other := range s.copies {
			s.identity.links = append(s.identity.links, &other.identity)
		}
	}
	for _, x := range order {
		if !p.cells[x].identity.plan(x, p.cells[x].payload) {
			return false
		}
	}
	// A guarded component need not include an atomic cell. Every
	// selected component of this kind has a captured entry-frame
	// root. Use declaration order to choose its layout deterministically.
	for _, x := range main.Dcl {
		s := p.slots[x]
		if s != nil && s.group != nil && s.shared && !s.identity.plan(x, x.Type().Elem()) {
			return false
		}
	}
	p.ids = make(map[ir.Node]childIndex)
	for _, op := range p.ops {
		if op.cell.identity.layout != nil {
			for _, arg := range op.inputs {
				if arg.slot == nil {
					p.ids[arg.source] = childIndex{}
				}
			}
		}
	}
	for _, s := range p.slots {
		if s.identity.layout != nil {
			for as := range s.stores {
				p.ids[as.Y] = childIndex{}
			}
		}
	}
	if len(p.ids) == 0 {
		return true
	}
	// A dynamic launch can use only the reservation of its own phase.
	reservations := make(map[*ir.RangeStmt]int64)
	for _, schedule := range cycles {
		for _, phase := range schedule {
			for _, launch := range phase.active {
				if loop, ok := launch.(*ir.RangeStmt); ok {
					reservations[loop] = phase.count
				}
			}
		}
	}
	var total int64
	var loops []versionLoop
	var walk func(*ir.Func) bool
	walk = func(fn *ir.Func) bool {
		if ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
			return false
		}
		reserve := func(n ir.Node) bool {
			if idx, ok := p.ids[n]; ok {
				next, valid := versionOrdinal(fn, loops, total)
				if idx.base != 0 || !valid {
					reject(n, "snapshot identity requires distinct bounded allocation sites")
					return true
				}
				p.ids[n] = next
				total += next.repeat
			}
			return false
		}
		var visit func(ir.Node) bool
		body := func(stmts ir.Nodes, dim versionLoop) bool {
			loops = append(loops, dim)
			stop := slices.ContainsFunc(stmts, visit)
			loops = loops[:len(loops)-1]
			return stop
		}
		visit = func(n ir.Node) bool {
			if reserve(n) {
				return true
			}
			switch v := n.(type) {
			case *ir.ForStmt:
				if key, trips := iterationSpace(fn, v); key != nil {
					if limit := workerCeiling(trips, math.MaxInt64); limit >= 0 {
						return body(v.Body, versionLoop{fn: fn, key: key, limit: max(1, limit)})
					}
				}
				return slices.ContainsFunc(p.singleCommits(v), reserve)
			case *ir.RangeStmt:
				return body(v.Body, versionLoop{fn: fn, loop: v, reservation: reservations[v]})
			case *ir.GoDeferStmt:
				if child := taskLiteral(v, fn); child != nil && workers[child].root != nil {
					return walk(child)
				}
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		return slices.ContainsFunc(fn.Body, visit)
	}
	if walk(main) {
		return false
	}
	valid := true
	for n, idx := range p.ids {
		if idx.base == 0 {
			reject(n, "snapshot identity requires a bounded launch and allocation path")
			valid = false
		}
	}
	return valid
}

type versionLoop struct {
	fn          *ir.Func
	loop        *ir.RangeStmt
	reservation int64
	key         *ir.Name
	limit       int64
}

// Prove a trip bound and stable key once per enclosing loop. A dynamic
// root launch can use the enclosing cycle's reservation. taskCycle.valid
// rechecks the root count (including any tree multiplier) before emission.
func (l *versionLoop) prepare() bool {
	if l.key != nil || l.limit == 1 {
		return true
	}
	r := l.loop
	limit := workerIterations(r)
	if limit < 0 && r.Label == nil && r.X.Type().IsInteger() && len(r.X.Init()) == 0 {
		if l.reservation != 0 {
			limit = l.reservation
		} else {
			limit = workerCeiling(r.X, math.MaxInt64)
		}
	}
	if limit < 0 {
		return false
	}
	l.limit = max(1, limit)
	if l.limit == 1 {
		return true
	}
	if r.Key == nil || ir.IsBlank(r.Key) {
		// An implicit iteration number may be captured by a descendant.
		// Give it the same per-iteration lifetime as a declared key.
		if r.Value != nil && !ir.IsBlank(r.Value) && (!r.Def || !r.DistinctVars) {
			return false
		}
		t := r.X.Type()
		if !t.IsInteger() {
			t = types.Types[types.TINT]
		}
		x := ir.NewNameAt(r.Pos(), typecheck.LookupNum(".ordinal", len(l.fn.Dcl)), t)
		x.Class, x.Curfn, x.Defn = ir.PAUTO, l.fn, r
		l.fn.Dcl = append(l.fn.Dcl, x)
		r.Key, r.Def, r.DistinctVars = x, true, true
	} else if !workerKey(l.fn, r) {
		return false
	}
	key := r.Key.(*ir.Name)
	if key.Curfn != l.fn || key.Addrtaken() || key == r.Value {
		return false
	}
	var writes ir.ReassignOracle
	writes.Init(l.fn)
	if writes.Reassigned(key) {
		return false
	}
	l.key = key
	return true
}

// Each dimension uses the product of all inner bounds as its stride.
// Check division before multiplication so even unreachable high indices
// cannot wrap into another allocation's interval.
func versionOrdinal(fn *ir.Func, loops []versionLoop, total int64) (childIndex, bool) {
	if total < 0 || total >= math.MaxInt64 {
		return childIndex{}, false
	}
	idx := childIndex{base: total + 1, repeat: 1}
	for i := len(loops) - 1; i >= 0; i-- {
		step := &loops[i]
		if !step.prepare() || step.limit > (math.MaxInt64-total)/idx.repeat {
			return childIndex{}, false
		}
		if step.limit > 1 {
			idx.steps = append(idx.steps, childStep{key: versionCapture(fn, step.key), stride: idx.repeat})
			idx.repeat *= step.limit
		}
	}
	return idx, true
}

func versionCapture(fn *ir.Func, x *ir.Name) *ir.Name {
	if fn == x.Curfn {
		return x
	}
	for _, v := range fn.ClosureVars {
		if v.Canonical() == x {
			return v
		}
	}
	return ir.NewClosureVar(x.Pos(), fn, versionCapture(fn.ClosureParent, x))
}

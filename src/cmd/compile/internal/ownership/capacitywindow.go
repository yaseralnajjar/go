// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// The final bound fixes the result capacity independently of any
// spare storage in the source. An outer cap need not expose that
// storage. The expressions for the bounds are still checked.
func cappedAtLength(v *ir.SliceExpr) bool {
	x, ok := v.X.(*ir.Name)
	return ok && v.Op() == ir.OSLICE3 && !x.Addrtaken() && !x.IsClosureVar() && currentLength(v.Max, x)
}

// withinLength reports whether slicing stays within the visible bytes
// whenever it succeeds. An omitted high bound, len(p), and len(p)-k for
// nonnegative k cannot exceed len(p). An invalid bound can still panic.
// The resulting header can still expose capacity to its users.
func (windows lengthWindows) withinLength(v *ir.SliceExpr) bool {
	// The bounds check alone may use spare capacity. A length proof
	// applies only to the header evaluated at this particular slice.
	if windows[v] == v.X {
		return true
	}
	if v.Op() != ir.OSLICE || v.Max != nil {
		return false
	}
	if v.High == nil || integerLiteral(v.High, 0) {
		return true
	}
	x, ok := v.X.(*ir.Name)
	return ok && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) && !x.Addrtaken() && !x.IsClosureVar() &&
		endOffset(v.High, x) >= 0
}

// A byte-to-string conversion needs only the visible bytes.
func readsBytes(v *ir.ConvExpr, src ir.Node) bool {
	return v.X == src && (v.Op() == ir.OBYTES2STR || v.Op() == ir.OBYTES2STRTMP)
}

func (checked capacityProofs) forwards(call *ir.CallExpr, v ir.Node) bool {
	// A spread copies the source's visible elements. The destination
	// can observe its spare capacity through reuse of the array.
	if call.Op() == ir.OAPPEND && call.IsDDD && len(call.Args) == 2 {
		return call.Args[1] == v && call.Args[0] != v
	}
	if call.Op() != ir.OCALLFUNC || call.GoDefer {
		return false
	}
	if cloneCallee(call) {
		return true
	}
	found := false
	for i, arg := range call.Args {
		if arg == v {
			found = true
			if !checked.elementsOnly(staticTarget(call), i) {
				return false
			}
		}
	}
	return found
}

// A two-index slice can reach beyond len even when the compiler has
// proved it is in bounds. Track those reads against length alone, before
// allowing a borrower to receive a header with a different capacity.
type capacityWindows struct {
	reads  map[*ir.SliceExpr]int64
	copies map[*ir.Name]*ir.AssignStmt
}

func (w *capacityWindows) borrow(checked capacityProofs, p *ir.Name, v *ir.SliceExpr, parent ir.Node) bool {
	if len(v.Init()) != 0 {
		return false
	}
	switch use := parent.(type) {
	case *ir.AssignStmt:
		if use.Y != v {
			return false
		}
		if use.X == p {
			return advanceStep(use, p) != 0 || clampCapacity(use, p)
		}
		x, ok := use.X.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != p.Curfn || x.Addrtaken() || x.IsClosureVar() || w.copies[x] != nil {
			return false
		}
		if w.copies == nil {
			w.copies = make(map[*ir.Name]*ir.AssignStmt)
		}
		w.copies[x] = use
	case *ir.CallExpr:
		if cappedAtLength(v) {
			return true
		}
		if !checked.forwards(use, v) {
			return false
		}
	case *ir.BinaryExpr:
		if use.Op() != ir.OCOPY || use.X != v && use.Y != v {
			return false
		}
	case *ir.UnaryExpr:
		if use.Op() != ir.OLEN && use.Op() != ir.OCLEAR || use.X != v {
			return false
		}
	case *ir.ConvExpr:
		if !readsBytes(use, v) {
			return false
		}
	default:
		return false
	}
	return checked.lengths.withinLength(v) || w.record(v)
}

// record defers a constant high bound to the length proof at the use.
// Even an in-bounds slice can reach spare capacity.
func (w *capacityWindows) record(v *ir.SliceExpr) bool {
	hi := bound(v.High, -1)
	if v.Op() != ir.OSLICE || v.Max != nil || hi < 0 || len(v.Init()) != 0 {
		return false
	}
	if w.reads == nil {
		w.reads = make(map[*ir.SliceExpr]int64)
	}
	w.reads[v] = hi
	return true
}

// bindString evaluates a window into a local before copying it.
// Check every use of that header, including uses on other paths.
// Captures have already been excluded by elementsOnly.
func (w capacityWindows) copiesOnly(fn *ir.Func) bool {
	var exposes func(ir.Node) bool
	exposes = func(n ir.Node) bool {
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool {
			x, ok := child.(*ir.Name)
			if !ok || w.copies[x] == nil {
				return exposes(child)
			}
			switch use := n.(type) {
			case *ir.Decl:
				return use.X != x
			case *ir.AssignStmt:
				return use != w.copies[x] || use.X != x
			case *ir.ConvExpr:
				return !readsBytes(use, x)
			}
			return true
		})
	}
	for _, stmt := range fn.Body {
		if exposes(stmt) {
			return false
		}
	}
	return true
}

func (w capacityWindows) valid(fn *ir.Func, p *ir.Name) bool {
	if len(w.copies) != 0 && !w.copiesOnly(fn) {
		return false
	}
	if len(w.reads) == 0 {
		return true
	}
	g, entry := joinedGraph(fn, nil, nil)
	return g.valid && w.prove(g.forward, entry, p, nil)
}

// Local conversions can share the graph and the reassignment check.
// A guard on a copied header says nothing about its source. Check the
// exact header at the use and leave capacity propagation to the caller.
func (f *capacityFlow) checkWindows(fn *ir.Func, windows map[*ir.Name]*capacityWindows) {
	if len(windows) == 0 {
		return
	}
	var writes ir.ReassignOracle
	writes.Init(fn)
	g, entry := joinedGraph(fn, nil, nil)
	for p, w := range windows {
		def, ok := p.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != p || p.Class != ir.PAUTO || p.Curfn != fn || p.IsClosureVar() ||
			writes.Reassigned(p) || !g.valid || !w.prove(g.forward, entry, p, def) {
			// Statement checking may prove a smaller length after a
			// header change. Require that proof for every pending use.
			for v := range w.reads {
				f.pending = append(f.pending, v)
			}
		}
	}
}

// A parameter may advance through a series of checked suffixes. A local
// starts a fresh lifetime whenever control returns to its declaration.
func (w capacityWindows) prove(f *forwardFlow, entry *flowPoint, p *ir.Name, origin *ir.AssignStmt) bool {
	proof := sliceLengths{origin: origin, reads: make(map[*flowPoint]int64), advances: make(map[*flowPoint]int64)}
	seen := make(map[*ir.SliceExpr]bool)
	for point, stmt := range f.stmt {
		switch s := stmt.(type) {
		case *ir.AssignStmt:
			if s.X == p {
				proof.advances[point] = advanceStep(s, p)
			}
		case *ir.RangeStmt:
			// Only the range expression is evaluated on entry. The
			// body may have its own guards and new declarations.
			stmt = s.X
		case *ir.AssignOpStmt, *ir.ReturnStmt, *ir.CallExpr:
		default:
			continue
		}
		ir.Visit(stmt, func(n ir.Node) {
			if v, ok := n.(*ir.SliceExpr); ok {
				if high, tracked := w.reads[v]; tracked {
					seen[v] = true
					proof.reads[point] = max(proof.reads[point], high)
				}
			}
		})
	}
	return len(seen) == len(w.reads) && proof.minimum(f, entry, p) != nil
}

// An advance invalidates the source checker's local extent. Once all
// incoming paths agree on a minimum, a call can borrow a constant
// interval within it. Restrict the proof to direct operands at this
// point. Never push a bound into an initializer or nested statement.
func markWindowBounds(stmt ir.Node, p *ir.Name, minimum int64) {
	var value ir.Node
	switch s := stmt.(type) {
	case *ir.AssignStmt:
		value = s.Y
	case *ir.AssignOpStmt:
		value = s.Y
	case *ir.ReturnStmt:
		if len(s.Results) == 1 {
			value = s.Results[0]
		}
	case *ir.CallExpr:
		value = s
	}
	call, ok := value.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer || len(call.Init()) != 0 || len(stmt.Init()) != 0 {
		return
	}
	for _, arg := range call.Args {
		v, ok := arg.(*ir.SliceExpr)
		if !ok || v.Op() != ir.OSLICE || v.X != p || v.Max != nil || len(v.Init()) != 0 || v.High == nil {
			continue
		}
		lo, hi := bound(v.Low, 0), bound(v.High, -1)
		if 0 <= lo && lo <= hi && hi <= minimum {
			v.SetBounded(true)
		}
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/reflectdata"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A fault can leave this frame only along a proven return edge. A fresh
// owner uses nil for that edge. It must never recover locally into a nil
// result, since the caller treats every normal return as non-nil.
func (c *checker) handlesFault() bool {
	if c.signals.owner(c.fn) {
		return !c.canRecover
	}
	if returnsOwnedSlice(c.fn) {
		return c.canRecover || c.signals.value(c.fn)
	}
	return (c.canRecover || c.signals[c.fn] != nil) && copyResults(c.fn.Type())
}

// A guard may repeat pure integer arithmetic. Exclude calls, loads
// through a reference, conversions that allocate, and operations that
// could themselves trap. In particular, signed overflow is defined by Go.
func stableOffset(v ir.Node) bool {
	if v == nil || len(v.Init()) != 0 || !v.Type().IsInteger() {
		return false
	}
	switch v.Op() {
	case ir.ONAME, ir.OLITERAL:
		return true
	case ir.ONEG, ir.OPLUS, ir.OBITNOT:
		return stableOffset(v.(*ir.UnaryExpr).X)
	case ir.OCONV, ir.OCONVNOP:
		return stableOffset(v.(*ir.ConvExpr).X)
	case ir.OLEN, ir.OCAP:
		x := v.(*ir.UnaryExpr).X
		return x.Op() == ir.ONAME && len(x.Init()) == 0 && (x.Type().IsString() || view(x.Type()))
	case ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH:
		// A constant divisor or a nonnegative shift cannot trap.
		// Keep the original expression so the bounds checker can
		// still see a mask, shift or remainder in a subscript.
		n := v.(*ir.BinaryExpr)
		return !integerTrap(n.Op(), n.Y) && stableOffset(n.X) && stableOffset(n.Y)
	case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		n := v.(*ir.BinaryExpr)
		return stableOffset(n.X) && stableOffset(n.Y)
	}
	return false
}

// Leave the original operand on the guarded operation. Later compiler
// passes can rewrite both trees independently.
func guardCopy(v ir.Node) ir.Node {
	return ir.DeepCopy(src.NoXPos, v)
}

func arithmeticFault(op ir.Op, x, y ir.Node) bool {
	return x.Type().IsInteger() && integerTrap(op, y) && stableOffset(y)
}

// integerTrap reports whether a typechecked integer operation needs
// a dynamic check. Only signed shift counts can be negative.
func integerTrap(op ir.Op, y ir.Node) bool {
	if y.Op() == ir.OLITERAL {
		return false
	}
	switch op {
	case ir.ODIV, ir.OMOD:
		return true
	case ir.OLSH, ir.ORSH:
		return y.Type().IsSigned()
	}
	return false
}

// faultSites collects the operations that must succeed before a store,
// return, branch or call. Use the same analysis when planning propagation
// through callers and when emitting the guard. Do not move a check past a
// call, a write or a short-circuit edge.
func faultSites(stmt ir.Node) expressionFaults {
	var sites expressionFaults
	switch n := stmt.(type) {
	case *ir.AssignOpStmt:
		if !sites.store(n.X, n.Y) {
			return nil
		}
		if arithmeticFault(n.AsOp, n.X, n.Y) {
			sites = append(sites, n)
		}
	case *ir.AssignStmt:
		if call, ok := n.Y.(*ir.CallExpr); ok && eagerAppend(n.X, call) {
			return eagerFaults(call.Args[1:])
		}
		if !sites.store(n.X, n.Y) {
			return nil
		}
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 {
			return nil
		}
		// Indexed destinations can fault after committing earlier stores.
		for _, x := range n.Lhs {
			if x.Op() != ir.ONAME || len(x.Init()) != 0 {
				return nil
			}
		}
		return resultFaults(n.Rhs)
	case *ir.ReturnStmt:
		return resultFaults(n.Results)
	case *ir.CallExpr:
		if !eagerCall(n) {
			return nil
		}
		return eagerFaults(n.Args)
	case *ir.IfStmt:
		if !sites.collect(n.Cond) {
			return nil
		}
	}
	return sites
}

// For a tuple the only execution before the stores is in the first
// result's initializer. Guard arguments of that exact call as a unit.
// Other initializers, dynamic callees and effectful operands are barriers.
func resultFaults(values ir.Nodes) expressionFaults {
	if len(values) < 2 {
		return eagerFaults(values)
	}
	call := resultInvocation(values)
	if call == nil {
		return eagerFaults(values)
	}
	inner := resultCallInit(values[0])
	if len(inner.Lhs) != len(values) || !directErrorCall(call) || call.RType != nil || call.Reshape ||
		len(call.Fun.Init()) != 0 || call.Fun.Type().NumParams() != len(call.Args) {
		return nil
	}
	tmp, ok := inner.Lhs[0].(*ir.Name)
	if !ok || tmp.Curfn == nil || !verifiedResultTemps(tmp.Curfn, call.Fun.Type(), inner, values) {
		return nil
	}
	return eagerFaults(call.Args)
}

// In s = append(s, ...), all arguments must succeed before growth
// can replace the backing store. Only guard the complete argument list.
// A nested append could itself mutate an input. A source append carries
// an element descriptor while a synthesized append can omit it.
func eagerAppend(dst ir.Node, call *ir.CallExpr) bool {
	if call.Op() != ir.OAPPEND || dst.Op() != ir.ONAME || len(dst.Init()) != 0 ||
		len(call.Args) < 2 || call.Args[0] != dst || call.IsDDD && len(call.Args) != 2 ||
		len(call.Init()) != 0 || call.Fun != nil || call.GoDefer || call.DeferAt != nil ||
		call.Reshape || len(call.KeepAlive) != 0 {
		return false
	}
	t := dst.Type()
	return t.IsSlice() && !t.HasShape() && (call.RType == nil || staticAddr(call.RType, reflectdata.TypeLinksym(t.Elem())))
}

// A deferred call or a goroutine has a separate registration edge.
func eagerArguments(n *ir.CallExpr) bool {
	if len(n.Init()) != 0 || n.GoDefer || n.DeferAt != nil || n.IsDDD || n.Reshape || n.RType != nil || len(n.KeepAlive) != 0 {
		return false
	}
	switch n.Op() {
	case ir.OPRINT, ir.OPRINTLN:
		return n.Fun == nil
	case ir.OCALLFUNC:
		return directTarget(n) != nil && len(n.Fun.Init()) == 0
	}
	return false
}

// Only standalone calls evaluate the entire argument list here.
func eagerCall(n *ir.CallExpr) bool {
	return eagerArguments(n) && (n.Op() != ir.OCALLFUNC || n.Type() == nil)
}

// Guard the list as a unit. Even a later operand can invalidate an
// earlier check if it calls a function or has an initializer.
func eagerFaults(values ir.Nodes) expressionFaults {
	var sites expressionFaults
	for _, v := range values {
		if !sites.collect(v) {
			return nil
		}
	}
	return sites
}

type expressionFaults []ir.Node

func (sites *expressionFaults) store(dst, value ir.Node) bool {
	if len(dst.Init()) != 0 || !sites.collect(value) {
		return false
	}
	if p, ok := dst.(*ir.StarExpr); ok && zeroSlot(p.X) != nil {
		return sites.collect(p)
	}
	return dst.Op() == ir.ONAME || dst.Op() == ir.OINDEX && sites.collect(dst)
}

// Failure handlers can observe the pre-statement state, but cannot
// distinguish different recovered payloads. Every guard operand must
// therefore be a stable value, independent of all the checked operations.
func (sites *expressionFaults) collect(v ir.Node) bool {
	stable := func(x ir.Node) bool {
		return x != nil && len(x.Init()) == 0 && (x.Op() == ir.ONAME || x.Op() == ir.OLITERAL)
	}
	if stable(v) {
		return true
	}
	if v == nil || len(v.Init()) != 0 {
		return false
	}
	switch n := v.(type) {
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
		default:
			if !arithmetic(n.Op()) {
				return false
			}
		}
		if !sites.collect(n.X) || !sites.collect(n.Y) {
			return false
		}
		if !arithmeticFault(n.Op(), n.X, n.Y) {
			return true
		}
	case *ir.UnaryExpr:
		switch n.Op() {
		case ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS:
			return sites.collect(n.X)
		case ir.OLEN, ir.OCAP:
			if _, ok := n.X.(*ir.SliceExpr); ok {
				return sites.collect(n.X)
			}
			return stable(n.X) && (view(n.X.Type()) || n.X.Type().IsString())
		default:
			return false
		}
	case *ir.ConvExpr:
		return (n.Op() == ir.OCONV || n.Op() == ir.OCONVNOP) && scalar(n.Type()) && sites.collect(n.X)
	case *ir.StarExpr:
		// A zero-declared slot may not have received an owner yet.
		// Never repeat the load itself in the guard.
		if n.Op() == ir.ODEREF && scalar(n.Type()) && stable(n.X) && pointer(n.X.Type()) {
			if zeroSlot(n.X) != nil {
				*sites = append(*sites, v)
			}
			return true
		}
		// A read of an owned pointer element cannot trap. The ordinary
		// element check must independently prove the slot live, in
		// bounds and non-nil. Never repeat this load in the guard.
		idx, ok := n.X.(*ir.IndexExpr)
		if n.Op() != ir.ODEREF || !scalar(n.Type()) || !ok || idx.Op() != ir.OINDEX || idx.RType != nil ||
			len(idx.Init()) != 0 || !pointerSlice(idx.X.Type()) {
			return false
		}
		x, ok := idx.X.(*ir.Name)
		return ok && (stableOffset(idx.Index) || fromEnd(idx.Index, x, math.MaxInt64))
	case *ir.IndexExpr:
		if n.Op() != ir.OINDEX || !stableOffset(n.Index) || !scalar(n.Type()) {
			return false
		}
		if deref, ok := n.X.(*ir.StarExpr); ok {
			// A checked array borrow is non-nil. The bound comes from
			// the type, so the guard never repeats a pointer load.
			if len(deref.Init()) != 0 || !stable(deref.X) || !n.X.Type().IsArray() {
				return false
			}
			if i := bound(n.Index, -1); i >= 0 && i < n.X.Type().NumElem() {
				return true
			}
		} else if !stable(n.X) || !(n.X.Type().IsArray() || n.X.Type().IsString() || view(n.X.Type())) {
			return false
		}
	case *ir.SliceExpr:
		if !guardableSlice(n) || n.Low != nil && !stableOffset(n.Low) ||
			n.High != nil && !stableOffset(n.High) || n.Max != nil && !stableOffset(n.Max) {
			return false
		}
		// Even a nil slice admits [:0]. A redundant guard here would
		// turn a reset into a spurious observation of spare capacity.
		if resetBase(n) != nil {
			return true
		}
	default:
		return false
	}
	*sites = append(*sites, v)
	return true
}

// Guarding or ordering the bounds must not repeat an effectful base.
func guardableSlice(s *ir.SliceExpr) bool {
	if len(s.Init()) != 0 || len(s.X.Init()) != 0 || s.X.Op() != ir.ONAME && s.X.Op() != ir.OLITERAL ||
		s.Low == nil && s.High == nil {
		return false
	}
	switch s.Op() {
	case ir.OSLICE, ir.OSLICE3:
		return view(s.X.Type())
	case ir.OSLICESTR:
		return s.X.Type().IsString() && s.Max == nil
	}
	return false
}

// Unsigned comparison at full width also detects negative signed
// indices, including those originally narrower than an int.
func invalidIndex(idx *ir.IndexExpr) ir.Node {
	pos := idx.Pos()
	width := types.Types[types.TUINT64]
	var length ir.Node
	if t := idx.X.Type(); t.IsArray() {
		length = ir.NewInt(pos, t.NumElem())
	} else {
		length = typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, idx.X))
	}
	return ir.NewBinaryExpr(pos, ir.OGE, typecheck.Conv(guardCopy(idx.Index), width), typecheck.Conv(length, width))
}

// On a short-circuit edge, keep each check inside its own operand.
// Only a complete condition or scalar result has no intermediate
// allocation or destination that must also be unwound.
type termGuard struct {
	operand *ir.Node
	sites   expressionFaults
}

func logicalFaults(stmt ir.Node) (*ir.LogicalExpr, []termGuard) {
	var result []termGuard
	root := logicalTerms(stmt, func(x *ir.Node) {
		var sites expressionFaults
		if sites.collect(*x) && len(sites) != 0 {
			result = append(result, termGuard{x, sites})
		}
	})
	if root == nil {
		return nil, nil
	}
	return (*root).(*ir.LogicalExpr), result
}

// An imported caller can supply any integer or slice length. Look for
// checks on unmodified inputs before the first branch or defer. Beyond
// that point, require a path through the actual branch predicates.
func entryFault(fn *ir.Func, writer writerPrefix) ir.Node {
	if site := prefixFault(fn); site != nil {
		return site
	}
	return conditionalFault(fn, writer)
}

func prefixFault(fn *ir.Func) ir.Node {
	input := func(x ir.Node) bool {
		p, ok := x.(*ir.Name)
		return ok && p.Class == ir.PPARAM && p.Curfn == fn && !ir.Reassigned(p)
	}
	for _, stmt := range fn.Body {
		if m := sizeFault(stmt); m != nil && (input(m.Len) || input(m.Cap)) {
			return m
		}
		for _, site := range faultSites(stmt) {
			switch n := site.(type) {
			case *ir.BinaryExpr:
				if input(n.Y) {
					return site
				}
			case *ir.AssignOpStmt:
				if input(n.Y) {
					return site
				}
			case *ir.IndexExpr:
				// A lifted search callback may already have a proof
				// covering every call through its private entry.
				if n.Bounded() {
					continue
				}
				if input(n.X) && (view(n.X.Type()) || n.X.Type().IsString()) ||
					input(n.Index) && n.Index.Type().IsSigned() {
					return site
				}
			}
		}
		// A synchronous call or a table update can precede a
		// fault on the same straight-line path. Neither registers
		// a handler nor tests the incoming argument.
		switch stmt.Op() {
		case ir.ODCL, ir.OAS, ir.OASOP, ir.OAS2, ir.OCALLFUNC, ir.ODELETE, ir.OCLEAR, ir.OCOPY:
		case ir.OBLOCK:
			// Folding an alias can leave an empty declaration.
			if len(stmt.Init()) != 0 || len(stmt.(*ir.BlockStmt).List) != 0 {
				return nil
			}
		default:
			return nil
		}
	}
	return nil
}

func implicitFault(stmt ir.Node) bool {
	if faultSites(stmt) != nil || receiveIndex(stmt) != nil || sizeFault(stmt) != nil {
		return true
	}
	_, terms := logicalFaults(stmt)
	return len(terms) != 0
}

// The frame audit must see every failure exit and the allocation
// prefix live at that point. A guard inside a nested expression or a
// loop post would be invisible to that audit.
func (c *checker) canGuard(direct bool) bool {
	return c.handlesFault() && (direct || c.frame == nil)
}

// Use one exceptional edge per eagerly evaluated group. Only expand
// compound assignments whose destination can safely be read twice.
func (c *checker) guardFault(stmt ir.Node, direct bool) ir.Node {
	if !c.canGuard(direct) {
		return stmt
	}
	// A saved prefix only depends on length. A redundant guard
	// against cap would make the allocation strategy observable.
	if as, ok := stmt.(*ir.AssignStmt); ok && c.savedLengths[as] {
		return stmt
	}
	sites := faultSites(stmt)
	if len(sites) == 0 {
		if c.frame != nil {
			return stmt
		}
		if root, terms := logicalFaults(stmt); len(terms) != 0 {
			c.guardedLogic, c.termGuards = root, terms
		}
		return stmt
	}
	if n, ok := sites[len(sites)-1].(*ir.AssignOpStmt); ok {
		x := n.X
		if idx, ok := x.(*ir.IndexExpr); ok {
			// sites.store proved that both the base and index are repeatable.
			// Use a separate read node for the same guarded element.
			read := guardCopy(idx).(*ir.IndexExpr)
			read.Assigned = false
			if len(sites) >= 2 && sites[len(sites)-2] == idx {
				read.SetBounded(true)
			}
			x = read
		} else if dst, ok := x.(*ir.StarExpr); ok && len(sites) >= 2 && sites[len(sites)-2] == dst {
			// Both the read and the store use the same checked slot.
			x = guardCopy(dst)
			c.recordDerefs(expressionFaults{x})
		}
		rhs := ir.NewBinaryExpr(n.Pos(), n.AsOp, x, n.Y)
		as := ir.NewAssignStmt(n.Pos(), n.X, rhs)
		as.SetInit(ir.TakeInit(n))
		stmt = typecheck.Stmt(as)
		sites[len(sites)-1] = as.Y
	}
	c.recordDerefs(sites)
	stmt.(ir.InitNode).PtrInit().Append(c.faultGuard(sites))
	return stmt
}

func (c *checker) faultGuard(sites expressionFaults) ir.Node {
	first := sites[0]
	invalid := guardCondition(first)
	for _, v := range sites[1:] {
		invalid = ir.NewLogicalExpr(v.Pos(), ir.OOROR, invalid, guardCondition(v))
	}
	return typecheck.Stmt(ir.NewIfStmt(first.Pos(), invalid, c.unwind(first, guardedPanic(sites)), nil))
}

// Install the proof on the exact operation checked by the guard.
func guardCondition(v ir.Node) ir.Node {
	pos := v.Pos()
	// Convert both sides at full width. A negative signed index compares
	// greater than every possible Go length, including on a narrow input.
	unsigned := func(x ir.Node) ir.Node { return typecheck.Conv(x, types.Types[types.TUINT64]) }
	length := func(x ir.Node) ir.Node {
		return unsigned(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OLEN, x)))
	}
	var invalid ir.Node
	switch n := v.(type) {
	case *ir.BinaryExpr:
		switch n.Op() {
		case ir.ODIV, ir.OMOD:
			invalid = ir.NewBinaryExpr(pos, ir.OEQ, guardCopy(n.Y), ir.NewZero(pos, n.Y.Type()))
			n.SetBounded(true)
		case ir.OLSH, ir.ORSH:
			invalid = ir.NewBinaryExpr(pos, ir.OLT, guardCopy(n.Y), ir.NewZero(pos, n.Y.Type()))
			// Nonnegative counts are legal even above the operand width.
			n.Y = typecheck.Conv(n.Y, n.Y.Type().ToUnsigned())
		}
	case *ir.StarExpr:
		invalid = ir.NewBinaryExpr(pos, ir.OEQ, n.X, ir.NewNilExpr(pos, n.X.Type()))
	case *ir.IndexExpr:
		invalid = invalidIndex(n)
		n.SetBounded(true)
	case *ir.SliceExpr:
		// The rightmost explicit bound can extend to cap(s) for a slice,
		// but only to len(s) for a string. Omitted high always means len.
		var limit ir.Node
		if n.Op() == ir.OSLICESTR {
			limit = length(n.X)
		} else {
			limit = unsigned(typecheck.Expr(ir.NewUnaryExpr(pos, ir.OCAP, n.X)))
		}
		compare := func(index ir.Node) {
			bad := ir.NewBinaryExpr(pos, ir.OGT, unsigned(guardCopy(index)), limit)
			if invalid == nil {
				invalid = bad
			} else {
				invalid = ir.NewLogicalExpr(pos, ir.OOROR, invalid, bad)
			}
			limit = unsigned(guardCopy(index))
		}
		if n.Max != nil {
			compare(n.Max)
		}
		if n.High != nil {
			compare(n.High)
		} else {
			limit = length(n.X)
		}
		if n.Low != nil {
			compare(n.Low)
		}
		n.SetBounded(true)
	}
	return invalid
}

// Preserve Go's result for counts at or above the operand width by only
// changing signedness, without marking the shift itself bounded.
func (c *checker) shiftCount(op ir.Op, count ir.Node) ir.Node {
	if op != ir.OLSH && op != ir.ORSH || !count.Type().IsSigned() || count.Op() == ir.OLITERAL {
		return count
	}
	if c.nonnegativeShift(count) {
		return typecheck.Conv(count, count.Type().ToUnsigned())
	}
	return count
}

func (c *checker) nonnegativeShift(count ir.Node) bool {
	// A range key can be nonnegative even when the length is unknown.
	if x, ok := count.(*ir.Name); ok && c.rangeBounds[x] != nil {
		return true
	}
	if sub, ok := count.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Init()) == 0 && integerLiteral(sub.Y, 1) {
		if x, ok := sub.X.(*ir.Name); ok && c.rangeBounds[x] != nil && c.knownNonzero(x) {
			return true
		}
	}
	// A comparison on a continuing branch can establish the sign
	// without proving an upper bound on the shift count.
	if low, high := c.integerBounds(count); low >= 0 && low <= high {
		return true
	}
	// Derived counts such as 8*i need a bound on the result in its
	// own type. A nonnegative input alone does not rule out overflow.
	_, high := c.arrayIndices.span(count)
	return high <= indexTypeMax(count.Type())
}

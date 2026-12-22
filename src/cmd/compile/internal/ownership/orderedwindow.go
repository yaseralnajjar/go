// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A checked input interval represents 0 <= low <= high <= len(input).
// Keep the positions in the signature, so a generic dictionary and
// forwarding functions can each use their own argument order.
type inputInterval struct {
	input, low, high *ir.Name
}

func intervalFor(fn *ir.Func, v ir.OwnershipView) inputInterval {
	param := func(i int) *ir.Name { x, _ := fn.Type().Param(i).Nname.(*ir.Name); return x }
	return inputInterval{param(v.Source), param(v.Window[0] - 1), param(v.Window[1] - 1)}
}

func validInterval(fn *ir.Func, v ir.OwnershipView) bool {
	if v.Window == [2]int{} {
		return true
	}
	if !v.Dynamic || v.Source < firstDataParam(fn) || v.Source >= fn.Type().NumParams() || v.Window[0] == v.Window[1] {
		return false
	}
	for _, n := range v.Window {
		if n <= firstDataParam(fn) || n > fn.Type().NumParams() || n-1 == v.Source || fn.Type().Param(n-1).Type != types.Types[types.TINT] {
			return false
		}
	}
	return true
}

// An explicit full-slice check excludes exactly the invalid intervals.
// A two-index slice only checks capacity and cannot supply this fact.
func intervalAssertion(fn *ir.Func, x *ir.Name) *ir.SliceExpr {
	if len(fn.Body) == 0 {
		return nil
	}
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || !ir.IsBlank(as.X) || len(as.Init()) != 0 {
		return nil
	}
	s, ok := as.Y.(*ir.SliceExpr)
	if !ok || s.Op() != ir.OSLICE3 || s.X != x || len(s.Init()) != 0 || !currentLength(s.Max, x) {
		return nil
	}
	return s
}

func inferInterval(fn *ir.Func, x *ir.Name, v ir.OwnershipView) [2]int {
	var lo, hi ir.Node
	if s := intervalAssertion(fn, x); s != nil {
		lo, hi = s.Low, s.High
	} else if len(fn.Body) == 1 && !ir.Reassigned(x) {
		// An adapter can pass its obligation through to the caller.
		call, ok := singleReturn(fn.Body[0]).(*ir.CallExpr)
		if !ok || viewSource(call) != x {
			return [2]int{}
		}
		w := typecheck.Target.OwnershipSummaries[directTarget(call)].View.Window
		if w == [2]int{} || w[0] > len(call.Args) || w[1] > len(call.Args) {
			return [2]int{}
		}
		lo, hi = call.Args[w[0]-1], call.Args[w[1]-1]
	} else {
		return [2]int{}
	}
	v.Window = [2]int{rangeParam(fn, lo) + 1, rangeParam(fn, hi) + 1}
	if !validInterval(fn, v) {
		return [2]int{}
	}
	return v.Window
}

// Callers discharge the check statically. Keep an independent check at
// the original entry, before any access or acquisition. A forwarding
// wrapper already reaches that check in its callee.
func (c *checker) intervalGuard(v ir.OwnershipView) ir.Node {
	if v.Window == [2]int{} {
		return nil
	}
	w := intervalFor(c.fn, v)
	s := intervalAssertion(c.fn, w.input)
	if s == nil {
		return nil
	}
	if s.Low != w.low || s.High != w.high {
		reject(s, "slice interval changed during lowering")
		return nil
	}
	c.fn.Body = c.fn.Body[1:]
	trap := typecheck.Call(s.Pos(), typecheck.LookupRuntime("ownershipFatal"), nil, false)
	// Evaluate the two required comparisons directly. Checking
	// len(input) <= cap(input) would add a spurious capacity read.
	pos := s.Pos()
	unsigned := func(n ir.Node) ir.Node { return typecheck.Conv(n, types.Types[types.TUINT64]) }
	reversed := ir.NewBinaryExpr(pos, ir.OGT, unsigned(w.low), unsigned(w.high))
	past := ir.NewBinaryExpr(pos, ir.OGT, unsigned(w.high), unsigned(s.Max))
	invalid := ir.NewLogicalExpr(pos, ir.OOROR, reversed, past)
	return typecheck.Stmt(ir.NewIfStmt(pos, invalid, ir.Nodes{trap}, nil))
}

func (c *checker) checkInterval(call *ir.CallExpr, fn *ir.Func, v ir.OwnershipView, deferred bool) {
	if deferred || len(call.Args) != fn.Type().NumParams() {
		reject(call, "slice interval requires a direct call")
		return
	}
	src, lo, hi := call.Args[v.Source], call.Args[v.Window[0]-1], call.Args[v.Window[1]-1]
	if !c.intervalFits(src, lo, hi) {
		reject(call, "cannot prove 0 <= low <= high <= len(input) for slice interval")
		return
	}
	c.contractCalls[call] = contractProof{target: fn, argument: src, window: [2]ir.Node{lo, hi}}
}

func matchesInterval(fn *ir.Func, v ir.OwnershipView, args ir.Nodes, endpoints [2]ir.Node) bool {
	return v.Window != [2]int{} && len(args) == fn.Type().NumParams() && validInterval(fn, v) &&
		endpoints == [2]ir.Node{args[v.Window[0]-1], args[v.Window[1]-1]}
}

func (c *checker) intervalFits(src, lo, hi ir.Node) bool {
	if !stableOffset(lo) || !stableOffset(hi) {
		return false
	}
	minLo, maxLo := c.endpointBounds(lo, -1)
	minHi, maxHi := c.endpointBounds(hi, -1)
	if minLo >= 0 && minLo <= maxLo && maxLo <= minHi && minHi <= maxHi && maxHi <= c.minimumLength(src) {
		return true
	}
	x, ok := src.(*ir.Name)
	if !ok || x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	own := typecheck.Target.OwnershipSummaries[c.fn].View
	if own.Window != [2]int{} {
		w := intervalFor(c.fn, own)
		if x == w.input && lo == w.low && hi == w.high && !ir.Reassigned(x) {
			return true
		}
	}
	window := ir.NewSliceExpr(src.Pos(), ir.OSLICE, src, lo, hi, nil)
	if _, ok := endWindow(window, x, c.extents[x]); ok {
		return true
	}
	if c.resliced[x] || ir.Reassigned(x) {
		return false
	}
	// The explicit endpoints of a call can be the implicit bounds
	// of the equivalent slice expression.
	if integerLiteral(lo, 0) {
		window.Low = nil
	} else if c.stableIndex(lo) == nil {
		return false
	}
	if currentLength(hi, x) {
		window.High = nil
	} else if c.stableIndex(hi) == nil {
		return false
	}
	return c.boundedInterval(window, x)
}

// lowerCompactions replaces an in-place append with an overlap-safe
// copy and a prefix update. For i <= j the suffix has len(s)-j
// elements, so the destination always fits without growth. The normal
// slice checker must prove every endpoint before code generation.
func lowerCompactions(fn *ir.Func) {
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Def || len(as.Init()) != 0 {
			return nil
		}
		app, ok := as.Y.(*ir.CallExpr)
		if !ok || app.Op() != ir.OAPPEND || !app.IsDDD || len(app.Args) != 2 || len(app.Init()) != 0 || app.GoDefer || app.DeferAt != nil || len(app.KeepAlive) != 0 || app.Fun != nil {
			return nil
		}
		x, ok := as.X.(*ir.Name)
		if !ok || x.Curfn != fn || !cursorHeader(x) || !scalar(x.Type().Elem()) {
			return nil
		}
		dst, a := app.Args[0].(*ir.SliceExpr)
		src, b := app.Args[1].(*ir.SliceExpr)
		if !a || !b || dst.X != x || !slicePrefix(dst) || src.Op() != ir.OSLICE || src.X != x || src.High != nil || src.Max != nil || len(src.Init()) != 0 || src.Low == nil || len(src.Low.Init()) != 0 {
			return nil
		}
		lo, hi := dst.High, src.Low
		var loss ir.Node
		pos := as.Pos()
		if i, j := bound(lo, -1), bound(hi, -1); i >= 0 && j > i && j <= maxOwnedBytes {
			loss = ir.NewInt(pos, j-i)
		} else {
			check := intervalAssertion(fn, x)
			if check == nil || check.Low != lo || check.High != hi || rangeParam(fn, lo) < 0 || rangeParam(fn, hi) < 0 ||
				lo.Type() != types.Types[types.TINT] || hi.Type() != types.Types[types.TINT] {
				return nil
			}
			loss = ir.NewBinaryExpr(pos, ir.OSUB, hi, lo)
		}
		to := ir.NewSliceExpr(pos, ir.OSLICE, x, lo, nil, nil)
		move := ir.NewBinaryExpr(pos, ir.OCOPY, to, src)
		move.RType = app.RType
		length := ir.NewUnaryExpr(pos, ir.OLEN, x)
		end := ir.NewBinaryExpr(pos, ir.OSUB, length, loss)
		as.Y = typecheck.Expr(ir.NewSliceExpr(pos, ir.OSLICE, x, nil, end, nil))
		return ir.Nodes{typecheck.Stmt(move), as}
	})
}

// intervalCut recognizes len(s)-(high-low). The shape alone proves
// neither ordering nor that the interval still fits the current header.
func intervalCut(s *ir.SliceExpr, x *ir.Name) (low, high *ir.Name) {
	if s.X != x || s.Low != nil || !slicePrefix(s) {
		return nil, nil
	}
	end, ok := s.High.(*ir.BinaryExpr)
	if !ok || end.Op() != ir.OSUB || !currentLength(end.X, x) {
		return nil, nil
	}
	loss, ok := end.Y.(*ir.BinaryExpr)
	if !ok || loss.Op() != ir.OSUB || len(loss.Init()) != 0 {
		return nil, nil
	}
	i, a := loss.Y.(*ir.Name)
	j, b := loss.X.(*ir.Name)
	if !a || !b || i.Type() != types.Types[types.TINT] || j.Type() != types.Types[types.TINT] {
		return nil, nil
	}
	return i, j
}

// A prefix retains capacity. A previously saved length can still
// delimit the obsolete tail if every intervening update only shrinks
// the prefix. The caller must separately verify every such update.
func (w inputInterval) tail(s *ir.SliceExpr) *ir.AssignStmt {
	n, ok := s.High.(*ir.Name)
	if !ok || !currentLength(s.Low, w.input) || n.Curfn != w.input.Curfn || n.Class != ir.PAUTO || n.IsClosureVar() || ir.Reassigned(n) {
		return nil
	}
	def, ok := n.Defn.(*ir.AssignStmt)
	if !ok || !def.Def || def.X != n || !currentLength(def.Y, w.input) {
		return nil
	}
	return def
}

func (w inputInterval) covers(s *ir.SliceExpr) bool {
	if i, j := intervalCut(s, w.input); i != nil {
		return i == w.low && j == w.high
	}
	return (s.Low == nil || s.Low == w.low || s.Low == w.high) &&
		(s.High == nil || s.High == w.high || s.High == w.low && s.Low != w.high)
}

type intervalWindows map[*ir.SliceExpr]ir.OwnershipInterval

// An input position must have the original header on every incoming
// path, including the first and all subsequent iterations.

func proveIntervals(fn *ir.Func, v ir.OwnershipView) intervalWindows {
	if v.Window == [2]int{} || !validInterval(fn, v) {
		return nil
	}
	w := intervalFor(fn, v)
	if w.input == nil || w.low == nil || w.high == nil || !cursorHeader(w.input) || ir.Reassigned(w.low) || ir.Reassigned(w.high) {
		return nil
	}
	g := newForwardGraph()
	f := g.forward
	sites := make(map[*ir.SliceExpr]*flowPoint)
	f.operand = func(n ir.Node, p *flowPoint) {
		s, ok := n.(*ir.SliceExpr)
		if !ok || s.X != w.input || s.Op() != ir.OSLICE || s.Max != nil || len(s.Init()) != 0 {
			return
		}
		if sites[s] != nil {
			g.valid = false
		}
		sites[s] = p
	}
	entry := g.list(fn.Body, new(flowPoint), flowTargets{})
	if !g.valid || len(sites) == 0 {
		return nil
	}
	// An untracked store, such as one nested inside a call initializer,
	// cannot participate in the proof.
	stores := make(map[ir.Node]bool)
	prefixes := true
	for _, n := range f.stmt {
		if writesIndex(n, w.input, nil) {
			stores[n] = true
			as, ok := n.(*ir.AssignStmt)
			// A constant prefix can restore an earlier length. A saved
			// tail additionally requires monotone shortening.
			prefixes = prefixes && ok && selfPrefix(as, w.input) && cursorPrefix(as, w.input) <= 0
		}
	}
	if anyWithHidden(fn, func(n ir.Node) bool {
		if addr, ok := n.(*ir.AddrExpr); ok && (addr.X == w.input || addr.X == w.low || addr.X == w.high) {
			return true
		}
		return writesIndex(n, w.low, w.high) || writesIndex(n, w.input, nil) && !stores[n]
	}) {
		return nil
	}
	changed := make(map[*flowPoint]bool)
	checkFlowStates(f, entry, false, func(p *flowPoint, moved bool) (bool, bool) {
		changed[p] = changed[p] || moved
		return moved || stores[f.stmt[p]], true
	})
	result := make(intervalWindows)
	for s, p := range sites {
		moved, seen := changed[p]
		if !seen || s.Low == nil && s.High == nil {
			continue
		}
		visible := !moved && w.covers(s)
		if !visible {
			// Every path must save the length before reading it back.
			def := w.tail(s)
			if !prefixes || def == nil || !savedLengthReaches(fn, f, entry, def, p) {
				continue
			}
		}
		result[s] = ir.OwnershipInterval{
			Source: w.input, Bounds: [2]*ir.Name{w.low, w.high},
			Low: s.Low, High: s.High, Visible: visible,
		}
	}
	return result
}

func savedLengthReaches(fn *ir.Func, f *forwardFlow, entry *flowPoint, def *ir.AssignStmt, use *flowPoint) bool {
	if anyWithHidden(fn, func(n ir.Node) bool {
		if addr, ok := n.(*ir.AddrExpr); ok && addr.X == def.X {
			return true
		}
		return n != def && writesIndex(n, def.X, nil)
	}) {
		return false
	}
	return checkFlowStates(f, entry, false, func(p *flowPoint, saved bool) (bool, bool) {
		return saved || f.stmt[p] == def, p != use || saved
	})
}

func (proof intervalWindows) verify(fn *ir.Func, v ir.OwnershipView) bool {
	if len(proof) == 0 {
		return true
	}
	after := proveIntervals(fn, v)
	for s, before := range proof {
		if after[s] != before {
			return false
		}
	}
	return true
}

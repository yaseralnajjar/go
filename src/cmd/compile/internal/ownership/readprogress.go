// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// proveReadProgress checks a loop of the form used by io.ReadAtLeast.
// The named result starts at zero. Every iteration enters with
// n < min <= len(buf), so returning any count in [0, len(buf[n:])] preserves
// 0 <= n <= len(buf) without overflow. A zero count need not terminate.
// Never assume a method follows the io.Reader contract based on its name.
func proveReadProgress(fn *ir.Func) *ir.Name {
	loop, n, buf := readWindow(fn, fn.Body)
	if loop == nil {
		return nil
	}
	tail := progressSlice(loop, n)
	if tail == nil || tail.X != buf {
		return nil
	}
	tail.SetBounded(true)

	// Bounding the projection alone says nothing about the result.
	// A later return could substitute a different count, or a deferred
	// call could change it during recovery.
	sig := fn.Type()
	if sig.Recv() != nil || sig.NumResults() != 2 || !errorSignature(sig) || sig.Result(0).Nname != n {
		return nil
	}
	if !ir.Any(fn, func(v ir.Node) bool {
		if ret, ok := v.(*ir.ReturnStmt); ok && len(ret.Results) != 0 {
			return len(ret.Results) != 2 || ret.Results[0] != n && !integerLiteral(ret.Results[0], 0)
		}
		return v.Op() == ir.ODEFER
	}) {
		return buf
	}
	return nil
}

// readWindow establishes the initial bounds and the identity of the
// only possible update. Both the source analysis and the final worker
// check verify that this update adds the count read into buf[n:].
func readWindow(fn *ir.Func, entry ir.Nodes) (*ir.ForStmt, *ir.Name, *ir.Name) {
	if len(entry) < 2 {
		return nil, nil, nil
	}
	guard, ok := entry[0].(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 || guard.Body[0].Op() != ir.ORETURN {
		return nil, nil, nil
	}
	check, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || check.Op() != ir.OLT || len(check.Init()) != 0 {
		return nil, nil, nil
	}
	limit, ok := check.Y.(*ir.Name)
	if !ok || limit.Class != ir.PPARAM || limit.Curfn != fn || limit.Type() != types.Types[types.TINT] || ir.Reassigned(limit) {
		return nil, nil, nil
	}
	loop, ok := entry[1].(*ir.ForStmt)
	if !ok || len(loop.Init()) != 0 || loop.Post != nil || len(loop.Body) < 2 {
		return nil, nil, nil
	}
	cond := loop.Cond
	if and, ok := cond.(*ir.LogicalExpr); ok && and.Op() == ir.OANDAND {
		cond = and.X
	}
	test, ok := cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.OLT || len(test.Init()) != 0 || test.Y != limit {
		return nil, nil, nil
	}
	n, ok := test.X.(*ir.Name)
	if !ok || n.Class != ir.PPARAMOUT || n.Curfn != fn || n.Addrtaken() || n.Type() != types.Types[types.TINT] {
		return nil, nil, nil
	}
	length, ok := check.X.(*ir.UnaryExpr)
	if !ok {
		return nil, nil, nil
	}
	buf, ok := length.X.(*ir.Name)
	if !ok || buf.Class != ir.PPARAM || buf.Curfn != fn || !view(buf.Type()) || !currentLength(check.X, buf) || ir.Reassigned(buf) {
		return nil, nil, nil
	}
	add := loop.Body[len(loop.Body)-1]
	if ir.Any(fn, func(v ir.Node) bool {
		return v.Op() == ir.OCLOSURE || v.Op() == ir.OGOTO || v != add && writesIndex(v, n, nil)
	}) {
		return nil, nil, nil
	}
	return loop, n, buf
}

// The assignment and the addition must be adjacent. Both the checked
// return count and the slice projection must belong to the same call.
func progressSlice(loop *ir.ForStmt, n *ir.Name) *ir.SliceExpr {
	body := loop.Body
	add, ok := body[len(body)-1].(*ir.AssignOpStmt)
	if !ok || add.X != n || add.AsOp != ir.OADD || len(add.Init()) != 0 {
		return nil
	}
	count, ok := add.Y.(*ir.Name)
	if !ok || count.Class != ir.PAUTO || count.Curfn != n.Curfn || count.Addrtaken() {
		return nil
	}
	as, ok := body[len(body)-2].(*ir.AssignListStmt)
	if !ok || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != count {
		return nil
	}
	call := errorTuple(as.Rhs)
	if !directErrorCall(call) || len(call.Args) != 2 || !readCountBound(errorTarget(call)) {
		return nil
	}
	tail, ok := call.Args[1].(*ir.SliceExpr)
	if !ok || tail.Op() != ir.OSLICE || tail.Low != n || tail.High != nil || tail.Max != nil || len(tail.Init()) != 0 {
		return nil
	}
	return tail
}

// A result is in [0,len(p)] under the indicated precondition.
// At control-flow joins the weaker bound wins.
type countBound uint8

const (
	countUnknown countBound = iota
	countNonempty
	countAnyLength
)

func countSignature(sig *types.Type) bool {
	return sig.Recv() != nil && sig.NumParams() == 1 && (view(sig.Param(0).Type) || sig.Param(0).Type.IsString()) &&
		errorSignature(sig) && sig.NumResults() == 2 && sig.Result(0).Type == types.Types[types.TINT]
}

func readCountSignature(sig *types.Type) bool {
	return countSignature(sig) && view(sig.Param(0).Type)
}

func readCountBound(fn *ir.Func) bool {
	return fn != nil && readCountSignature(fn.Type()) && methodCountBound(fn) != countUnknown
}

// A local method must establish the bound on every path. A bare return
// uses the zero result if no assignment, alias or deferred call can alter
// it. Imported methods require the same proof from their defining package.
func methodCountBound(fn *ir.Func) countBound {
	if fn == nil || !countSignature(fn.Type()) {
		return countUnknown
	}
	if fn.Sym().Pkg != types.LocalPkg {
		fact := typecheck.Target.OwnershipSummaries[fn]
		if fact.ErrorResult && fact.CountAllLengths {
			return countAnyLength
		}
		if fact.ErrorResult && fact.BoundedRead {
			return countNonempty
		}
		return countUnknown
	}
	if !concreteDeclaration(fn) {
		return countUnknown
	}
	sig := fn.Type()
	p, _ := sig.Param(0).Nname.(*ir.Name)
	out, _ := sig.Result(0).Nname.(*ir.Name)
	if p == nil || out == nil || out.Addrtaken() || ir.Reassigned(p) {
		return countUnknown
	}
	var guards countGuards
	seen := false
	bound := countAnyLength
	bad := ir.Any(fn, func(n ir.Node) bool {
		if n.Op() == ir.OCLOSURE || n.Op() == ir.ODEFER || n.Op() == ir.OGOTO || writesIndex(n, out, nil) {
			return true
		}
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		seen = true
		if len(ret.Results) == 0 {
			return false
		}
		if len(ret.Results) != 2 {
			return true
		}
		b := resultCountBound(ret.Results[0], p)
		if b != countAnyLength && guards.prove(fn, ret, p) {
			b = countAnyLength
		}
		bound = min(bound, b)
		return bound == countUnknown
	})
	if !seen || bad {
		return countUnknown
	}
	return bound
}

// Share one graph across projections and results requiring a path proof.
// Counts need a single definition. The source header may be shortened.
type countGuards struct {
	flow  *forwardFlow
	entry *flowPoint
}

func (g *countGuards) init(fn *ir.Func) {
	if g.flow != nil {
		return
	}
	graph := newForwardGraph()
	g.flow = graph.forward
	g.flow.events = make(map[ir.Node]*flowPoint)
	ir.Visit(fn, func(v ir.Node) {
		if v.Op() == ir.ORETURN || prefixTarget(v) != nil {
			g.flow.events[v] = nil
		}
	})
	entry := graph.list(fn.Body, new(flowPoint), flowTargets{})
	if graph.valid {
		g.entry = entry
	}
}

// Every value of the parameter must fit inside its entry length.
// Reslicing to capacity can grow a short input. Require a dominating
// length check before a fixed cut, even on a loop backedge.
func (g *countGuards) inputBound(fn *ir.Func, p *ir.Name) bool {
	if !ir.Reassigned(p) {
		return true
	}
	if p.Addrtaken() || p.IsClosureVar() {
		return false
	}
	g.init(fn)
	if g.entry == nil {
		return false
	}
	return !ir.Any(fn, func(n ir.Node) bool {
		if !writesIndex(n, p, nil) {
			return false
		}
		if prefixTarget(n) != p {
			return true
		}
		s := n.(*ir.AssignStmt).Y.(*ir.SliceExpr)
		if s.Op() != ir.OSLICE || s.Max != nil || len(s.Init()) != 0 || len(n.Init()) != 0 {
			return true
		}
		if s.High == nil || currentLength(s.High, p) {
			return false
		}
		size := bound(s.High, -1)
		at := g.flow.events[n]
		if size < 0 || at == nil {
			return true
		}
		// Prove the upper bound against the entry length, not
		// the current header. Every intervening write is checked
		// by the same induction, so earlier guards still apply.
		return size != 0 && !g.flow.checkGuard(g.entry, at, nil, false, func(test *ir.BinaryExpr, yes bool) bool {
			x, t, f := lengthBounds(test)
			return x == p && (yes && t >= size || !yes && f >= size)
		})
	})
}

func (g *countGuards) prove(fn *ir.Func, ret *ir.ReturnStmt, p *ir.Name) bool {
	n, ok := ret.Results[0].(*ir.Name)
	size := bound(ret.Results[0], -1)
	if len(ret.Init()) != 0 || size < 0 && (!ok || !stableCountLocal(fn, n) || n.Addrtaken()) {
		return false
	}
	g.init(fn)
	at := g.flow.events[ret]
	if g.entry == nil || at == nil {
		return false
	}

	// The current length is bounded by the entry length. A fixed-size
	// result needs a sufficient input on every edge to this return,
	// including when the status is an error.
	if size >= 0 {
		return g.flow.checkGuard(g.entry, at, p, false, func(test *ir.BinaryExpr, yes bool) bool {
			x, onTrue, onFalse := lengthBounds(test)
			return x == p && (yes && onTrue >= size || !yes && onFalse >= size)
		})
	}

	// A count summary supplies the upper bound even on failure.
	// Only a successful status from this exact call can discharge
	// the lower bound in place of a test on the count itself.
	var status *ir.Name
	upper := false
	if as, ok := n.Defn.(*ir.AssignListStmt); ok && as.Def && as.Op() == ir.OAS2 && len(as.Lhs) == 2 && as.Lhs[0] == n {
		if buf, nonnegative := callCount(errorTuple(as.Rhs)); buf == p {
			if nonnegative {
				return true
			}
			upper = true
			if err, ok := as.Lhs[1].(*ir.Name); ok && err.Defn == as && stableCountLocal(fn, err) {
				status = err
			}
		}
	}
	if !upper && !g.flow.checkGuard(g.entry, at, n, false, func(test *ir.BinaryExpr, yes bool) bool {
		if test.X != n || !currentLength(test.Y, p) {
			return false
		}
		if yes {
			return test.Op() == ir.OLE || test.Op() == ir.OLT || test.Op() == ir.OEQ
		}
		return test.Op() == ir.OGT || test.Op() == ir.OGE || test.Op() == ir.ONE
	}) {
		return false
	}
	return g.flow.checkGuard(g.entry, at, n, false, func(test *ir.BinaryExpr, yes bool) bool {
		if status != nil {
			err, tag, nonNil := errorTest(test)
			if err == status && tag == "" && nonNil != yes {
				return true
			}
		}
		return nonnegativeCount(test, yes, n)
	})
}

func negativeCount(cond ir.Node, n *ir.Name) bool {
	b, ok := cond.(*ir.BinaryExpr)
	return ok && b.Op() == ir.OLT && len(b.Init()) == 0 && b.X == n && integerLiteral(b.Y, 0)
}

func invalidCount(cond ir.Node, n, p *ir.Name) bool {
	bad, ok := cond.(*ir.LogicalExpr)
	if !ok || bad.Op() != ir.OOROR || len(bad.Init()) != 0 || !negativeCount(bad.X, n) {
		return false
	}
	hi, ok := bad.Y.(*ir.BinaryExpr)
	return ok && hi.Op() == ir.OGT && len(hi.Init()) == 0 && hi.X == n && currentLength(hi.Y, p)
}

// Either operand of copy bounds its result. Look through a single
// unmodified binding, preserving effects.
func resultCountBound(v ir.Node, p *ir.Name) countBound {
	if x, ok := v.(*ir.Name); ok && x.Class == ir.PAUTO && x.Curfn == p.Curfn {
		if as, ok := x.Defn.(*ir.AssignStmt); ok && as.Def && as.X == x && as.Y != nil && !ir.Reassigned(x) {
			v = as.Y
		}
	}
	if integerLiteral(v, 0) || currentLength(v, p) {
		return countAnyLength
	}
	if integerLiteral(v, 1) {
		return countNonempty
	}
	if copyBound(v, p) != nil {
		return countAnyLength
	}
	return countUnknown
}

// A checked read into a nonempty slice permits buf[:n] when the
// method proves its count and neither name can be reassigned.
// Both bindings may be inside a loop. A fresh iteration must execute
// the same declarations before either name is in scope.
func proveReadPrefixes(fn *ir.Func, buffers map[*ir.Name]bool) {
	ir.Visit(fn, func(v ir.Node) {
		s, ok := v.(*ir.SliceExpr)
		if !ok || s.Op() != ir.OSLICE || s.Low != nil && !integerLiteral(s.Low, 0) || s.Max != nil || len(s.Init()) != 0 {
			return
		}
		n, ok := s.High.(*ir.Name)
		if !ok || n.Curfn != fn || n.Class != ir.PAUTO || n.IsClosureVar() {
			return
		}
		as, ok := n.Defn.(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OAS2 || !as.Def || len(as.Lhs) != 2 || as.Lhs[0] != n || ir.Reassigned(n) {
			return
		}
		call := errorTuple(as.Rhs)
		if call == nil || len(call.Args) != 2 || call.Args[1] != s.X {
			return
		}
		buf, ok := s.X.(*ir.Name)
		if ok && buf.Curfn == fn && (buffers[buf] || exactSliceLength(buf) > 0) && readCountBound(errorTarget(call)) {
			s.SetBounded(true)
		}
	})
}

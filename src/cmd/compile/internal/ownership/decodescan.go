// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A decoder may validate and count before allocating exactly
// len(src) - scale*count bytes. Prove both loops together. At each
// token boundary their input cursors agree and the output cursor
// equals the bytes consumed less the accumulated savings. Because
// each token contributes a nonnegative output width, no prefix can
// write beyond the final count. A failed validation exits before make.
func decoderCounts(fn *ir.Func, counts initialCounts) initialCounts {
	for at := 3; at+2 < len(fn.Body); at++ {
		as, ok := fn.Body[at].(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		m, ok := as.Y.(*ir.MakeExpr)
		if !ok || m.Op() != ir.OMAKESLICE || m.Cap != nil || len(m.Init()) != 0 || !m.Type().IsSlice() || !m.Type().Elem().IsKind(types.TUINT8) {
			continue
		}
		dst := recordLocal(fn, as)
		if dst == nil || !recordDecl(as, dst) {
			continue
		}
		n, rhs := cursorInit(fn, fn.Body[at-1])
		sub, ok := rhs.(*ir.BinaryExpr)
		if n == nil || n != m.Len || !ok || sub.Op() != ir.OSUB {
			continue
		}
		length, ok := sub.X.(*ir.UnaryExpr)
		if !ok || length.Op() != ir.OLEN || len(length.Init()) != 0 {
			continue
		}
		src, ok := length.X.(*ir.Name)
		if !ok || !src.Type().IsString() || src.Curfn != fn || src.IsClosureVar() {
			continue
		}

		// Only a guard returning from the function may separate the count
		// from its use. The private counters cannot escape to a callback.
		end := at - 2
		for end > 0 && decoderExit(fn.Body[end]) {
			end--
		}
		if end < 1 {
			continue
		}
		count, zero := cursorInit(fn, fn.Body[end-1])
		if count == nil || !integerLiteral(zero, 0) {
			continue
		}
		scale := countScale(sub.Y, count)
		if scale <= 0 || scale > maxOwnedBytes {
			continue
		}
		out, zero := cursorInit(fn, fn.Body[at+1])
		if out == nil || !integerLiteral(zero, 0) {
			continue
		}
		first, ok := newDecodePass(fn, fn.Body[end], src, count)
		if !ok {
			continue
		}
		second, ok := newDecodePass(fn, fn.Body[at+2], src, out)
		if !ok || ir.Reassigned(src) || ir.Reassigned(n) || ir.Reassigned(dst) {
			continue
		}
		// A jump could enter a pass out of order. Closures unrelated
		// to either pass need no special treatment.
		if ir.Any(fn, func(n ir.Node) bool {
			if cl, ok := n.(*ir.ClosureExpr); ok {
				return capturesLocal(cl.Func, count) || capturesLocal(cl.Func, out) ||
					capturesLocal(cl.Func, first.index) || capturesLocal(cl.Func, second.index)
			}
			return n.Op() == ir.OGOTO
		}) {
			continue
		}

		checks := make(map[*ir.IndexExpr]bool)
		if !allPartitions(func(p *intPartition) bool {
			a, b := first, second
			if !a.walk(p, a.body, checks) || a.read == 0 || a.delta > a.read/scale {
				return false
			}
			b.dst = dst
			b.available = a.read
			b.width = a.read - scale*a.delta
			return b.walk(p, b.body, checks) && b.read == a.read && b.delta == b.width
		}) {
			continue
		}
		if counts == nil {
			counts = make(initialCounts)
		}
		counts[rhs] = sizeInterval{0, maxOwnedBytes}
		for index := range checks {
			index.SetBounded(true)
		}
	}
	return counts
}

func countScale(v ir.Node, count *ir.Name) int64 {
	if v == count {
		return 1
	}
	mul, ok := v.(*ir.BinaryExpr)
	if !ok || mul.Op() != ir.OMUL || len(mul.Init()) != 0 {
		return -1
	}
	a, b := mul.X, mul.Y
	if b == count {
		a, b = b, a
	}
	if a == count && len(b.Init()) == 0 {
		return bound(b, -1)
	}
	return -1
}

// A staged return may have a block of local definitions before it.
// No control transfer may bypass the return, or write a cursor while
// evaluating the guard.
func decoderExit(n ir.Node) bool {
	g, ok := n.(*ir.IfStmt)
	if !ok || len(g.Init()) != 0 || len(g.Else) != 0 || ir.Any(g.Cond, func(n ir.Node) bool { return len(n.Init()) != 0 }) {
		return false
	}
	body := g.Body
	for len(body) == 1 && body[0].Op() == ir.OBLOCK && len(body[0].Init()) == 0 {
		body = body[0].(*ir.BlockStmt).List
	}
	if len(body) == 0 || body[len(body)-1].Op() != ir.ORETURN {
		return false
	}
	for _, n := range body[:len(body)-1] {
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def || !declarationsOnly(as.Init()) {
			return false
		}
	}
	return true
}

type decodePass struct {
	body                     ir.Nodes
	src, index, counter, dst *ir.Name
	available, width         int64 // maximum readable and writable bytes at token entry
	read, delta              int64 // advances of index and counter
	next                     bool
}

func newDecodePass(fn *ir.Func, n ir.Node, src, counter *ir.Name) (decodePass, bool) {
	loop, ok := n.(*ir.ForStmt)
	if !ok || len(loop.Init()) != 1 || loop.Label != nil || loop.Post != nil {
		return decodePass{}, false
	}
	index, zero := cursorInit(fn, loop.Init()[0])
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if index == nil || !integerLiteral(zero, 0) || !ok || test.Op() != ir.OLT || test.X != index || len(test.Init()) != 0 || !currentLength(test.Y, src) {
		return decodePass{}, false
	}
	return decodePass{body: loop.Body, src: src, index: index, counter: counter, available: 1}, true
}

// The shared partition test checks the comparison and its constant.
// Its variable must be the byte at the current token boundary.
func (d *decodePass) leadingByte(n ir.Node) *ir.IndexExpr {
	var key ir.Node
	switch branch := n.(type) {
	case *ir.IfStmt:
		test, ok := branch.Cond.(*ir.BinaryExpr)
		if !ok {
			return nil
		}
		key = test.X
		if _, ok := key.(*ir.IndexExpr); !ok {
			key = test.Y
		}
	case *ir.SwitchStmt:
		key = branch.Tag
	}
	at, ok := key.(*ir.IndexExpr)
	if !ok || at.X != d.src || at.Index != d.index || len(at.Init()) != 0 {
		return nil
	}
	return at
}

// Follow the selected byte partition in both passes. A continue ends
// the current token. Unknown operations invalidate the entire proof.
func (d *decodePass) walk(p *intPartition, body ir.Nodes, checks map[*ir.IndexExpr]bool) bool {
	for _, stmt := range body {
		if d.next {
			break
		}
		switch n := stmt.(type) {
		case *ir.IfStmt, *ir.SwitchStmt:
			if d.read != 0 {
				return false
			}
			if d.dst == nil && decoderExit(n) {
				if !d.guard(n.(*ir.IfStmt).Cond, checks) {
					return false
				}
				continue
			}
			at := d.leadingByte(n)
			if at == nil {
				return false
			}
			arm, ok := p.branch(n, at, false)
			if !ok || !d.walk(p, arm, checks) {
				return false
			}
			checks[at] = true
		case *ir.AssignOpStmt:
			step, ok := partitionLiteral(n.Y)
			if !ok || step <= 0 || step > maxOwnedBytes || n.AsOp != ir.OADD || len(n.Init()) != 0 {
				return false
			}
			switch n.X {
			case d.index:
				if d.read != 0 || step > d.available {
					return false
				}
				d.read = step
			case d.counter:
				if d.delta != 0 {
					return false
				}
				d.delta = step
			default:
				return false
			}
		case *ir.AssignStmt:
			if d.dst == nil || n.Y == nil || !d.operands(n.Y, checks) {
				return false
			}
			if n.Def {
				x, ok := n.X.(*ir.Name)
				if !ok || x.Defn != n || !recordDecl(n, x) || !scalar(x.Type()) {
					return false
				}
			} else {
				dst, ok := n.X.(*ir.IndexExpr)
				if !ok || dst.X != d.dst || len(n.Init()) != 0 || !d.operands(dst, checks) {
					return false
				}
			}
		case *ir.BranchStmt:
			if n.Op() != ir.OCONTINUE || n.Label != nil || len(n.Init()) != 0 {
				return false
			}
			d.next = true
		default:
			return false
		}
	}
	return true
}

// Only the false edge reaches the next disjunct or statement. The
// length and each offset fit in maxOwnedBytes, so i+k fits in int.
func (d *decodePass) guard(n ir.Node, checks map[*ir.IndexExpr]bool) bool {
	if len(n.Init()) != 0 {
		return false
	}
	if or, ok := n.(*ir.LogicalExpr); ok && or.Op() == ir.OOROR {
		return d.guard(or.X, checks) && d.guard(or.Y, checks)
	}
	if test, ok := n.(*ir.BinaryExpr); ok && test.Op() == ir.OGE && currentLength(test.Y, d.src) {
		if k := scanOffset(test.X, d.index); k >= 0 && k < maxOwnedBytes {
			d.available = max(d.available, k+1)
			return true
		}
	}
	return d.operands(n, checks)
}

// Read and store offsets are relative to the cursors at token entry.
// Collect evidence first. No node is marked until all paths agree.
func (d *decodePass) operands(v ir.Node, checks map[*ir.IndexExpr]bool) bool {
	return !ir.Any(v, func(n ir.Node) bool {
		if len(n.Init()) != 0 {
			return true
		}
		at, ok := n.(*ir.IndexExpr)
		if !ok {
			return false
		}
		var offset, limit int64
		switch at.X {
		case d.src:
			if d.read != 0 {
				return true
			}
			offset, limit = scanOffset(at.Index, d.index), d.available
		case d.dst:
			if d.delta != 0 {
				return true
			}
			offset, limit = scanOffset(at.Index, d.counter), d.width
		default:
			return false
		}
		if offset < 0 || offset >= limit {
			return true
		}
		checks[at] = true
		return false
	})
}

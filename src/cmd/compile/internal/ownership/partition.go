// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmp"
	"go/constant"
	"math"

	"cmd/compile/internal/ir"
)

// An integer partition describes one path through a decision tree.
// Start with the whole remaining interval. Each comparison against a
// constant trims the right endpoint to keep its ordering unchanged.
// Short-circuited operands cannot affect that path anywhere in the
// surviving interval. Repeat at hi+1 to cover the complete domain.
type intPartition struct {
	lo, hi int64
}

func partitionLiteral(n ir.Node) (int64, bool) {
	if n == nil || len(n.Init()) != 0 || !ir.IsConst(n, constant.Int) {
		return 0, false
	}
	return constant.Int64Val(n.Val())
}

// Every value in the retained interval has this ordering with k.
func (p *intPartition) compare(k int64) int {
	order := cmp.Compare(p.lo, k)
	switch order {
	case -1:
		p.hi = min(p.hi, k-1)
	case 0:
		p.hi = k
	}
	return order
}

func (p *intPartition) test(n, x ir.Node) (bool, bool) {
	if len(n.Init()) != 0 {
		return false, false
	}
	if b, ok := n.(*ir.LogicalExpr); ok {
		v, ok := p.test(b.X, x)
		if !ok || v == (b.Op() == ir.OOROR) {
			return v, ok
		}
		return p.test(b.Y, x)
	}
	b, ok := n.(*ir.BinaryExpr)
	if !ok || !b.Op().IsCmp() {
		return false, false
	}
	a, c := b.X, b.Y
	if b.Y == x {
		a, c = b.Y, b.X
	}
	k, ok := partitionLiteral(c)
	if !ok || a != x {
		return false, false
	}
	order := p.compare(k)
	if b.Y == x {
		order = -order
	}
	switch b.Op() {
	case ir.OEQ:
		return order == 0, true
	case ir.ONE:
		return order != 0, true
	case ir.OLT:
		return order < 0, true
	case ir.OLE:
		return order <= 0, true
	case ir.OGT:
		return order > 0, true
	case ir.OGE:
		return order >= 0, true
	}
	return false, false
}

// branch selects a body whose execution is guaranteed throughout p.
// A tagged switch may dispatch on a local, side-effect-free classifier.
// Do not follow calls in the classifier itself.
func (p *intPartition) branch(n, x ir.Node, classify bool) (ir.Nodes, bool) {
	if len(n.Init()) != 0 {
		return nil, false
	}
	switch b := n.(type) {
	case *ir.IfStmt:
		v, ok := p.test(b.Cond, x)
		if !ok {
			return nil, false
		}
		if v {
			return b.Body, true
		}
		// The frontend keeps a block around an explicit else.
		if len(b.Else) == 1 {
			if block, ok := b.Else[0].(*ir.BlockStmt); ok && len(block.Init()) == 0 {
				return block.List, true
			}
		}
		return b.Else, true
	case *ir.SwitchStmt:
		var tag int64
		if b.Tag != nil && b.Tag != x {
			name, ok := x.(*ir.Name)
			if !classify || !ok {
				return nil, false
			}
			v, ok := p.classify(b.Tag, name)
			if !ok {
				return nil, false
			}
			tag = v
		}
		var miss ir.Nodes
		for _, arm := range b.Cases {
			if len(arm.Init()) != 0 {
				return nil, false
			}
			if len(arm.List) == 0 {
				miss = arm.Body
			}
			for _, e := range arm.List {
				var hit, ok bool
				if b.Tag == nil {
					hit, ok = p.test(e, x)
				} else {
					k, valid := partitionLiteral(e)
					if b.Tag == x {
						hit, ok = p.compare(k) == 0, valid
					} else {
						hit, ok = k == tag, valid
					}
				}
				if !ok {
					return nil, false
				}
				if hit {
					return arm.Body, true
				}
			}
		}
		return miss, true
	}
	return nil, false
}

func (p *intPartition) classify(n ir.Node, x *ir.Name) (int64, bool) {
	fn := directTarget(n)
	if !scanLeaf(fn) || len(n.Init()) != 0 || len(fn.Body) > 2 || fn.Type().NumParams() != 1 || fn.Type().NumResults() != 1 {
		return 0, false
	}
	args := n.(*ir.CallExpr).Args
	param, _ := fn.Type().Param(0).Nname.(*ir.Name)
	if param == nil || len(args) != 1 || args[0] != x || param.Type() != x.Type() {
		return 0, false
	}
	body, ok := p.branch(fn.Body[0], param, false)
	if !ok {
		return 0, false
	}
	if len(fn.Body) == 2 {
		if _, ok := fn.Body[0].(*ir.IfStmt); !ok {
			return 0, false
		}
		if len(body) == 0 {
			body = fn.Body[1:]
		}
	}
	if len(body) != 1 {
		return 0, false
	}
	return partitionLiteral(singleReturn(body[0]))
}

func scanLeaf(fn *ir.Func) bool {
	return fn != nil && concreteBody(fn) && fn.Sym().Linkname == "" && fn.Pragma&^ir.Noinline == 0
}

// Bound compile time on a long chain of comparisons. Exhausting the
// budget leaves the checks in place, just like an unknown predicate.
func allPartitions(check func(*intPartition) bool) bool {
	lo := int64(math.MinInt64)
	for range 128 {
		p := intPartition{lo, math.MaxInt64}
		if !check(&p) {
			return false
		}
		if p.hi == math.MaxInt64 {
			return true
		}
		lo = p.hi + 1
	}
	return false
}

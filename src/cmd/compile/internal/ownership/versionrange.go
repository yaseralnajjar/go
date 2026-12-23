// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"math"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Layout compatibility is symmetric, value flow is directional. A
// comparison moves no value, and copying x into y does not make later
// assignments to y possible values of x. Each slot has a group of its
// own producers. Edges carry the entire value at the same byte offset.
type versionGroup struct {
	inputs  []ir.Node
	sources []*versionGroup
}

// All paths through main pass top-level statements in order. A read
// there can see writes in its statement (including loop backedges) and
// earlier statements, including any worker launched by then. A worker
// may keep running during later statements, so its reads see the whole
// history. Share prefixes instead of linking every read to every write.
// Run after lowering so nested updates have their final typed arguments.
func (p *publicationPlan) reachingStores() {
	for _, c := range p.cells {
		ops := c.operations
		slices.SortStableFunc(ops, func(a, b *ir.CallExpr) int {
			return p.ops[a].index - p.ops[b].index
		})
		var history *versionGroup
		var workers []*versionGroup
		last := -1
		for _, call := range ops {
			op := p.ops[call]
			if op.index != last {
				next := new(versionGroup)
				if history != nil {
					next.sources = []*versionGroup{history}
				}
				history = next
				last = op.index
			}
			if op.method != "Load" {
				// A failed conditional exchange leaves the old value.
				// Only the replacement can contribute a new value.
				history.inputs = append(history.inputs, call.Args[len(call.Args)-1])
			}
			if s := p.slots[call]; s != nil {
				if op.worker {
					workers = append(workers, s.group)
				} else {
					s.group.sources = append(s.group.sources, history)
				}
			}
		}
		for _, g := range workers {
			g.sources = append(g.sources, history)
		}
	}
}

type versionField struct {
	group  *versionGroup
	offset int64
}

type versionRanges struct {
	roots   map[ir.Node]*versionGroup
	indices indexIntervals
	spans   map[versionField]indexInterval
}

// Use the normalized value operands, before any later pass splits
// aggregate assignments or lifts worker captures. Collect all facts
// against the same IR before removing any control-flow edges.
func (slots versionSlots) proveVersions(pkg *ir.Package) {
	r := versionRanges{roots: make(map[ir.Node]*versionGroup), spans: make(map[versionField]indexInterval)}
	for key, s := range slots {
		if s.group == nil {
			continue
		}
		if s.storage != nil {
			key = s.storage
		}
		r.roots[key] = s.group
		for _, source := range s.sources {
			s.group.sources = append(s.group.sources, source.group)
		}
		for as := range s.stores {
			s.group.inputs = append(s.group.inputs, as.Y)
		}
	}
	if len(r.roots) == 0 {
		return
	}
	var branches []*ir.IfStmt
	for _, fn := range pkg.Funcs {
		oracle := indexOracle(fn)
		ir.VisitList(fn.Body, func(n ir.Node) {
			switch v := n.(type) {
			case *ir.IfStmt:
				branches = append(branches, v)
			case *ir.RangeStmt:
				if v.Def && v.Key != nil {
					r.indices.recordRange(fn, v, oracle())
				}
			default:
				r.indices.recordDefinition(fn, n, oracle)
			}
		})
	}
	for _, b := range branches {
		// Keep the condition in place. Loads synchronize even when
		// the comparison is redundant and Swap also writes the cell.
		if result, known := r.condition(b.Cond); known {
			if result {
				b.Else = nil
			} else {
				b.Body = nil
			}
		}
	}
}

// A literal may omit fields or use explicit array keys. Missing
// elements contribute zero. A nonliteral aggregate provides no proof.
func (r versionRanges) input(n ir.Node, offset int64, leaf *types.Type) (indexInterval, versionField) {
	unknown := interval(0, math.MaxUint64)
	if n == nil || len(n.Init()) != 0 || n.Type() == nil || n.Type().IsUntyped() || offset < 0 || offset >= n.Type().Size() {
		return unknown, versionField{}
	}
	if next, ok := r.source(n, offset); ok {
		return indexInterval{}, next
	}
	if n.Type().IsInteger() {
		if offset != 0 || !types.IdenticalStrict(n.Type(), leaf) {
			return unknown, versionField{}
		}
		return r.indices.interval(n), versionField{}
	}
	lit, ok := n.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OARRAYLIT && lit.Op() != ir.OSTRUCTLIT {
		return unknown, versionField{}
	}
	var next int64
	for _, e := range lit.List {
		var start int64
		if lit.Op() == ir.OSTRUCTLIT {
			key, ok := e.(*ir.StructKeyExpr)
			if !ok || key.Field.Offset < 0 {
				return unknown, versionField{}
			}
			start, e = key.Field.Offset, key.Value
		} else {
			if pair, ok := e.(*ir.KeyExpr); ok {
				next, e = bound(pair.Key, -1), pair.Value
			}
			if next < 0 || next >= lit.Type().NumElem() {
				return unknown, versionField{}
			}
			start = next * lit.Type().Elem().Size()
			next++
		}
		if offset >= start && offset-start < e.Type().Size() {
			return r.input(e, offset-start, leaf)
		}
	}
	return interval(0, 0), versionField{}
}

func (r versionRanges) source(n ir.Node, offset int64) (versionField, bool) {
	for len(n.Init()) == 0 {
		switch v := n.(type) {
		case *ir.SelectorExpr:
			if v.Op() != ir.ODOT || v.Prealloc != nil || v.Selection == nil || v.Offset() < 0 {
				return versionField{}, false
			}
			offset += v.Offset()
			n = v.X
			continue
		case *ir.IndexExpr:
			i := bound(v.Index, -1)
			if v.Op() != ir.OINDEX || !v.X.Type().IsArray() || i < 0 || i >= v.X.Type().NumElem() {
				return versionField{}, false
			}
			offset += i * v.Type().Size()
			n = v.X
			continue
		case *ir.Name:
			n = v.Canonical()
		}
		g := r.roots[n]
		return versionField{g, offset}, g != nil
	}
	return versionField{}, false
}

// A field can be carried forward from a previous generation, even
// through a different field, record or publication. Follow the copies
// to all concrete inputs. A cycle is not a source of new values.
func (r versionRanges) operand(n ir.Node) (indexInterval, bool) {
	root, ok := r.source(n, 0)
	if !ok {
		return indexInterval{}, false
	}
	if span, ok := r.spans[root]; ok {
		return span, true
	}
	seen := map[versionField]bool{root: true}
	work := []versionField{root}
	lo, hi := uint64(math.MaxUint64), uint64(0)
	for len(work) > 0 {
		f := work[len(work)-1]
		work = work[:len(work)-1]
		if len(f.group.inputs) == 0 && len(f.group.sources) == 0 {
			hi = math.MaxUint64
			break
		}
		for _, source := range f.group.sources {
			next := versionField{source, f.offset}
			if !seen[next] {
				seen[next] = true
				work = append(work, next)
			}
		}
		for _, src := range f.group.inputs {
			v, next := r.input(src, f.offset, n.Type())
			if next.group == nil {
				lo = min(lo, v.lo)
				hi = max(hi, v.hi)
			} else if !seen[next] {
				seen[next] = true
				work = append(work, next)
			}
		}
	}
	if lo > hi || hi == math.MaxUint64 {
		lo, hi = 0, math.MaxUint64
	}
	span := interval(lo, hi)
	r.spans[root] = span
	return span, true
}

func (r versionRanges) condition(n ir.Node) (bool, bool) {
	switch b := n.(type) {
	case *ir.LogicalExpr:
		// A single operand can determine the result. The original
		// expression still controls short-circuit evaluation.
		stop := b.Op() == ir.OOROR
		x, ok := r.condition(b.X)
		if ok && x == stop {
			return x, true
		}
		y, known := r.condition(b.Y)
		return y, known && (ok || y == stop)
	case *ir.UnaryExpr:
		if b.Op() == ir.ONOT {
			x, ok := r.condition(b.X)
			return !x, ok
		}
	case *ir.BinaryExpr:
		if !b.Op().IsCmp() || !b.X.Type().IsInteger() || !types.IdenticalStrict(b.X.Type(), b.Y.Type()) {
			break
		}
		x, left := r.operand(b.X)
		y, right := r.operand(b.Y)
		if !left && !right {
			break
		}
		if !left {
			x = r.indices.interval(b.X)
		}
		if !right {
			y = r.indices.interval(b.Y)
		}
		return compareIntervals(b.Op(), x, y)
	}
	return false, false
}

// The interval analysis uses MaxUint64 for an unknown signed operand,
// which might be negative. Never treat it as a nonnegative interval.
func compareIntervals(op ir.Op, x, y indexInterval) (bool, bool) {
	if x.hi == math.MaxUint64 || y.hi == math.MaxUint64 {
		return false, false
	}
	switch op {
	case ir.OEQ, ir.ONE:
		if x.hi < y.lo || y.hi < x.lo {
			return op == ir.ONE, true
		}
		if x.lo == x.hi && y.lo == y.hi {
			return op == ir.OEQ, true
		}
	case ir.OLT, ir.OGE:
		return (x.hi < y.lo) == (op == ir.OLT), x.hi < y.lo || x.lo >= y.hi
	case ir.OLE, ir.OGT:
		return (x.hi <= y.lo) == (op == ir.OLE), x.hi <= y.lo || x.lo > y.hi
	}
	return false, false
}

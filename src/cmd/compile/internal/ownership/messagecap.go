// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A receive may expose capacity only if every possible sender preserves
// it. Analyze each fresh channel independently. Follow arguments into
// local bodies and count all other references, including hidden uses.
// An alias, unknown callee or cycle leaves capacity private.
type messageCaps struct {
	local   map[*ir.Func]bool
	private map[*ir.Name]bool
	known   map[*ir.Name]bool
}

func (m *messageCaps) exact(recv ir.Node) bool {
	if recv == nil || recv.Op() != ir.ORECV {
		return false
	}
	ch, ok := recv.(*ir.UnaryExpr).X.(*ir.Name)
	if !ok || ch.Class != ir.PAUTO || ch.IsClosureVar() {
		return false
	}
	as, ok := ch.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != ch || as.Y == nil || as.Y.Op() != ir.OMAKECHAN || len(as.Init()) != 1 {
		return false
	}
	decl, ok := as.Init()[0].(*ir.Decl)
	return ok && decl.X == ch && m.preserved(ch, 2) // declaration and definition
}

func (m *messageCaps) preserved(ch *ir.Name, accounted int) bool {
	if ok, seen := m.known[ch]; seen {
		return ok
	}
	fn := ch.Curfn
	if !m.local[fn] || !concreteBody(fn) || ch.Addrtaken() || ch.IsClosureVar() || ir.Reassigned(ch) {
		return false
	}
	m.known[ch] = false
	writes := indexOracle(fn)
	ok := !ir.Any(fn, func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.UnaryExpr:
			if v.X == ch && (v.Op() == ir.ORECV || v.Op() == ir.OCLOSE || v.Op() == ir.OLEN || v.Op() == ir.OCAP) {
				accounted++
			}
		case *ir.SendStmt:
			if v.Chan == ch {
				accounted++
				return !m.payload(fn, v.Value, writes)
			}
		case *ir.CallExpr:
			for i, arg := range v.Args {
				if workerChannel(arg) != ch {
					continue
				}
				target := directTarget(v)
				if target == nil || v.Op() != ir.OCALLFUNC || v.IsDDD || len(v.Args) != target.Type().NumParams() {
					return true
				}
				p, _ := target.Type().Param(i).Nname.(*ir.Name)
				if p == nil || p.Curfn != target || p.Class != ir.PPARAM || !p.Type().IsChan() ||
					!types.Identical(p.Type().Elem(), ch.Type().Elem()) || !m.preserved(p, 0) {
					return true
				}
				accounted++
			}
		}
		return false
	}) && channelReferences(fn)[ch] == accounted
	m.known[ch] = ok
	return ok
}

// An unchanged make header has the requested capacity. Projecting it
// preserves the ordinary cap-low relationship. Full slices and imported
// results share the same explicit-capacity proof as return statements.
func (m *messageCaps) payload(fn *ir.Func, v ir.Node, writes func() *ir.ReassignOracle) bool {
	if s, ok := v.(*ir.SliceExpr); ok {
		x := sliceProjection(s)
		if x == nil {
			return false
		}
		if s.Op() == ir.OSLICE3 && s.Max != nil {
			return true
		}
		v = x
	}
	return knownCapacity(fn, v, writes, m)
}

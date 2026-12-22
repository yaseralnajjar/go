// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Replay the writer budget against the scheduler's actual dispatch
// table. Neither a reserved upper bound nor a reused slot is an exact
// execution count.
func (w *workerPlan) validSequenceLaunches(sequences []*ir.OwnershipSequence) bool {
	for _, seq := range sequences {
		if !seq.Local.Type().IsArray() || seq.Cell == nil || seq.Local.Type() != seq.Cell.Type() || len(seq.Writers) == 0 {
			return false
		}
		left := seq.Local.Type().NumElem()
		seen := make(map[*ir.Func]bool)
		for _, writer := range seq.Writers {
			if seen[writer.Func] || writer.Func == nil || writer.Launch == nil {
				return false
			}
			seen[writer.Func] = true
			if writer.Trips <= 0 || len(writer.Stores) == 0 || writer.Trips > left/int64(len(writer.Stores)) {
				return false
			}
			left -= writer.Trips * int64(len(writer.Stores))
			found := false
			for _, site := range w.sites {
				if site.target == nil {
					return false
				}
				if site.target.Func != writer.Func {
					continue
				}
				if found || site.stmt != writer.Launch || site.count != writer.Trips || site.dynamic != nil || site.batch != nil || site.group {
					return false
				}
				found = true
			}
			if !found {
				return false
			}
		}
		if left != 0 {
			return false
		}
	}
	return true
}

// The counter starts in private zeroed storage. Only an immediate unit
// increment may follow a store. Account for every use, including hidden
// operands. The ordinary lock audit covers both accesses and checks the
// payload independently. Consequently the kth store writes slot k.
func (a *mutexAudit) checkSequenceWrites(fn *ir.Func) {
	a.stores = nil
	pkg := typecheck.Target
	if pkg == nil || pkg.PackageOwnership == nil {
		return
	}
	for _, seq := range pkg.OwnershipSequences {
		if seq.Cell == nil || !sharedArray(seq.Cell) || seq.Cell.Type() != seq.Local.Type() ||
			seq.Count.Defn != nil || seq.Count.Type() != types.Types[types.TINT] || !guardableValue(seq.Count) {
			a.fail(seq.Count, "invalid shared sequence storage")
			return
		}
		uses := 0
		anyWithHidden(fn, func(n ir.Node) bool {
			if n == seq.Count {
				uses++
			}
			return false
		})
		for _, writer := range seq.Writers {
			if writer.Func != fn {
				continue
			}
			if !a.sequenceWriter(fn, seq, writer.Stores) {
				a.fail(fn, "cannot verify shared sequence writer")
				return
			}
			uses -= 2 * len(writer.Stores)
		}
		if uses != 0 {
			a.fail(fn, "unaccounted shared sequence counter access")
			return
		}
	}
}

// Require the original sequence of top-level store/advance pairs.
// Only the ordinary, separately audited lock regions may intervene.
func (a *mutexAudit) sequenceWriter(fn *ir.Func, seq *ir.OwnershipSequence, stores []*ir.AssignStmt) bool {
	if len(stores) == 0 || anyWithHidden(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return false
	}
	depth := 0
	for i := 0; i < len(fn.Body); i++ {
		stmt := fn.Body[i]
		if _, op := mutexCall(stmt); op == "Lock" {
			depth++
			continue
		} else if op == "Unlock" {
			depth--
			if depth < 0 {
				return false
			}
			continue
		}
		if depth == 0 && sequenceInput(fn, stmt) {
			continue
		}
		if depth == 0 || stmt.Op() != ir.OAS && stmt.Op() != ir.OASOP {
			return false
		}
		if stmt != stores[0] {
			continue
		}
		as := stores[0]
		at, ok := as.X.(*ir.IndexExpr)
		if !ok || at.Op() != ir.OINDEX || at.X != seq.Cell || at.Index != seq.Count || at.RType != nil ||
			len(at.Init()) != 0 || as.Def || len(as.Init()) != 0 || i+1 >= len(fn.Body) || a.fixed && !at.Bounded() {
			return false
		}
		i++
		add, ok := fn.Body[i].(*ir.AssignOpStmt)
		if !ok || add.X != seq.Count || add.AsOp != ir.OADD || len(add.Init()) != 0 || !integerLiteral(add.Y, 1) {
			return false
		}
		if a.stores == nil {
			a.stores = make(map[*ir.IndexExpr]*ir.OwnershipSequence)
		}
		if a.stores[at] != nil {
			return false
		}
		a.stores[at] = seq
		stores = stores[1:]
		if len(stores) == 0 {
			return true
		}
	}
	return false
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Copying a pointer or slice preserves its current target. Capturing the
// variable instead observes the binding for the lifetime of the worker.
// Give each unconditional replacement a distinct name only if every
// worker that can see the old binding has joined before the store.
// The cell and guard passes still check the underlying storage together.
type sharedBinding struct {
	current *ir.Name
	readers map[*ir.GoDeferStmt]bool
}

func (tasks *taskChecks) splitSharedBindings(pkg *ir.Package, main *ir.Func, workers workerRoots) bool {
	slots := make(sharedBindings)
	for _, stmt := range main.Body {
		as, ok := stmt.(*ir.AssignStmt)
		if !ok || as.Def {
			continue
		}
		x := recordLocal(main, as)
		if x == nil || !sharedReborrow(as, x) || !view(x.Type()) && !pointer(x.Type()) || !sharedField(x.Type().Elem()) {
			continue
		}
		def, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !def.Def || def.X != x || !recordDecl(def, x) || def.Y == nil {
			continue
		}
		slots[x] = &sharedBinding{current: x}
	}
	if len(slots) == 0 {
		return true
	}

	uses := slots.captures(pkg, main, workers)
	if len(uses) == 0 {
		return true
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if x, ok := n.(*ir.Name); ok {
			if b := slots[x]; b != nil {
				return b.current
			}
			return x
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	order := tasks.borrowOrder(main)
	for i, stmt := range main.Body {
		for _, w := range order.advance(i, stmt) {
			for _, v := range uses[w.site] {
				x := v.Canonical()
				b := slots[x]
				if b == nil {
					continue
				}
				if b.readers == nil {
					b.readers = make(map[*ir.GoDeferStmt]bool)
				}
				b.readers[w.site] = true
				v.Defn = b.current
				v.SetSym(b.current.Sym())
				if v.Outer == x {
					v.Outer = b.current
				}
			}
			delete(uses, w.site)
		}
		if as, ok := stmt.(*ir.AssignStmt); ok && !as.Def {
			x, _ := as.X.(*ir.Name)
			if b := slots[x]; b != nil {
				if !order.release(b.readers) {
					reject(as, "cannot reassign a captured borrow before its workers join")
					return false
				}
				b.readers = nil
				// The RHS, including a reslice of x, reads the old version.
				as.Y = edit(as.Y)
				b.current = bindOwnerSlot(main, as, x.Type())
				continue
			}
		}
		main.Body[i] = edit(stmt)
	}
	if len(uses) != 0 {
		reject(main, "cannot identify the launch of a captured borrow")
		return false
	}
	return true
}

type sharedBindings map[*ir.Name]*sharedBinding

// Keep only bindings whose complete set of uses can be versioned.
func (slots sharedBindings) captures(pkg *ir.Package, main *ir.Func, workers workerRoots) map[*ir.GoDeferStmt][]*ir.Name {
	// A closure outside the registered tree can observe a future
	// assignment. Every descendant of a root sees the same binding.
	uses := make(map[*ir.GoDeferStmt][]*ir.Name)
	var captured ir.NameSet
	for _, fn := range pkg.Funcs {
		for _, v := range fn.ClosureVars {
			x := v.Canonical()
			if slots[x] == nil {
				continue
			}
			if !workers.captures(fn, v) || v.Addrtaken() {
				delete(slots, x)
				continue
			}
			captured.Add(x)
			site := workers[fn].root
			uses[site] = append(uses[site], v)
		}
	}
	for x := range slots {
		if !captured.Has(x) {
			delete(slots, x)
		}
	}
	if len(slots) == 0 {
		return nil
	}

	// Between top-level stores one definition must reach every use.
	// Exclude jumps, nested stores, parallel assignment and any write
	// by a worker. Writing through a binding is a separate operation.
	var top ir.Node
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if n.Op() == ir.OGOTO {
			return true
		}
		storageTargets(n, func(dst ir.Node) {
			x, ok := dst.(*ir.Name)
			if !ok || slots[x.Canonical()] == nil {
				return
			}
			as, ok := n.(*ir.AssignStmt)
			if ok && n == top && (x.Defn == as || sharedReborrow(as, x)) {
				return
			}
			delete(slots, x.Canonical())
		})
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, top = range main.Body {
		if check(top) {
			return nil
		}
	}
	top = nil
	for fn := range workers {
		if check(fn) {
			return nil
		}
	}
	if len(slots) == 0 {
		return nil
	}

	return uses
}

// Only split assignments that can denote a reborrow. A replacement
// allocation or transfer must retain its original cleanup obligations.
func sharedReborrow(as *ir.AssignStmt, x *ir.Name) bool {
	if as.Op() != ir.OAS || as.Def || len(as.Init()) != 0 || as.Y == nil || as.Y.Type() != x.Type() {
		return false
	}
	switch as.Y.Op() {
	case ir.OADDR:
		return sharedProjection(ir.OuterValue(as.Y.(*ir.AddrExpr).X)) != nil
	case ir.ONAME, ir.OSLICE, ir.OSLICE3:
		return true
	}
	return false
}

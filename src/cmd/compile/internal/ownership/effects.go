// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// A borrow must be exclusive if the callee can write through it, directly
// or through another call. nil denotes an exclusive access, including calls
// into packages whose write effects are unavailable.
type argument struct {
	loan
	partition slicePartition
	param     *ir.Name
	at        ir.Node
	readOnly  bool       // certified by the defining package
	cells     stackCells // possible byte ranges in a local aggregate
	fields    []byte     // set only for an exact pointer receiver
}

func (a argument) mayWrite(writes map[*ir.Name]bool) bool {
	return !a.readOnly && writes[a.param]
}

// Arguments sharing one root. Guard facts are local to the call,
// while the callee's write effects are resolved after checking all bodies.
type argumentGroup struct {
	order  callOrder
	args   []argument
	limits []sliceLimit
}

type effects struct {
	keyStores []keyStore
	keyMoves  ir.NameSet
	encoders  builderCalls
	entryArgs map[borrowSite]bool          // synchronous reborrows of exclusive map entries
	required  map[borrowSite]bool          // loans that require a shared argument
	bindings  map[borrowSite]argumentProof // argument bindings checked after lowering
	words     map[*ir.CallExpr]genericRead
	tables    frozenTables
	indices   indexPlans
	lookups   map[*ir.CallExpr]lookupGuard
	joined    map[*ir.Name][]*ir.Name // incoming parameters selected by a local loan
	// callers[p] contains caller parameters passed as p. A write through
	// p makes all of those parameters writable too. For strings the
	// disqualifying effect is retaining the header beyond the call.
	callers map[*ir.Name][]*ir.Name
	groups  []argumentGroup
}

func (e *effects) pass(root, param *ir.Name) {
	if sources := e.joined[root]; len(sources) > 0 {
		e.callers[param] = append(e.callers[param], sources...)
		return
	}
	if root != nil && (e.tables[root] != nil || staticRecord(root) || scalarTable(root) || root.Class == ir.PPARAM && (pointer(root.Type()) || view(root.Type()) || recordReceiver(root.Type()) || BorrowableMapType(root.Type()))) {
		e.callers[param] = append(e.callers[param], root)
	}
}

func (c *checker) write(n ir.Node) {
	if !c.stringSlot(n) && !copiedRowField(c.fn, n) {
		c.effects.pass(c.place(n).root, nil)
	}
}

// Follow write effects back to callers after checking every body. The
// worklist also handles forward declarations and cycles independently of
// the order in which the frontend provides functions.
func (e *effects) check() map[*ir.Name]bool {
	writes := map[*ir.Name]bool{nil: true}
	queue := []*ir.Name{nil}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		for _, caller := range e.callers[p] {
			if staticRecord(caller) {
				reject(caller, "cannot write through a static record borrow")
				continue
			}
			if e.tables[caller] != nil || scalarTable(caller) {
				reject(caller, "cannot write through a frozen table borrow")
				continue
			}
			if caller.Class == ir.PAUTO {
				if loop, ok := caller.Defn.(*ir.RangeStmt); ok {
					if stringList(loop.X.Type()) {
						reject(caller, "borrowed string cannot escape its list iteration")
					} else {
						reject(caller, "borrowed map key cannot be reassigned or escape its iteration")
					}
					continue
				}
				reject(caller, "owned string cannot be reassigned or escape its scope")
				continue
			}
			if !writes[caller] {
				writes[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	// An exclusive loan may grant write access to one argument.
	// Overlapping arguments still require the ordinary group proof.
	for site := range e.entryArgs {
		if !site.bound(e.bindings[site]) {
			reject(site.call, "map entry requires an immediate call with a checked pointer parameter")
		}
	}
	for site := range e.required {
		if !site.readOnly(e.bindings[site], writes) {
			reject(site.call, "overlapping exclusive borrows in call")
		}
	}
	for _, group := range e.groups {
		for i, arg := range group.args {
			for _, prev := range group.args[:i] {
				if (arg.mayWrite(writes) || prev.mayWrite(writes)) && arg.intersects(prev) && !arg.partition.disjoint(prev.partition, group.limits, group.order) {
					reject(arg.at, "overlapping exclusive borrows in call")
					break
				}
			}
		}
	}
	return writes
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

// AssignmentWrites tracks the destinations already visited in a
// simultaneous assignment. A later operand that may observe one of
// these writes must be saved before any destination is updated.
// The zero value describes the start of an assignment.
type AssignmentWrites struct {
	names          NameSet
	memory, result bool
}

// Record adds a destination. Pass the root variable for a direct
// assignment (including a field or array element), nil for an indirect
// store. hasDefer reports whether an earlier defer has been seen.
func (w *AssignmentWrites) Record(name *Name, hasDefer bool) {
	switch {
	case name == nil:
		w.memory = true
	case name.Class == PPARAMOUT && hasDefer:
		// A result becomes visible to deferred calls if evaluation
		// of a later expression panics (#43835).
		w.result = true
	case IsBlank(name):
		// A blank destination cannot occur in an expression.
	default:
		w.RecordLocal(name, name.Addrtaken() || !name.OnStack())
	}
}

// RecordLocal records a variable with known storage, including before
// escape analysis has marked captures that need an address.
func (w *AssignmentWrites) RecordLocal(name *Name, shared bool) {
	if shared {
		w.memory = true
	} else {
		w.names.Add(name)
	}
}

// AffectsLocal checks a variable with the same storage information.
func (w *AssignmentWrites) AffectsLocal(name *Name, shared bool) bool {
	return w.result || w.names.Has(name) || w.memory && shared
}

// Affects reports whether n itself may observe a previous write.
// Use Any(n, writes.Affects) to check an entire ordered expression.
func (w *AssignmentWrites) Affects(n Node) bool {
	if x, ok := n.(*Name); ok && x.Op() == ONAME {
		return w.AffectsLocal(x, w.memory && x.Class != PFUNC && (x.Addrtaken() || !x.OnStack()))
	}
	return w.result || w.memory && readsMemory(n)
}

// readsMemory reports whether the evaluation of n directly reads from
// memory that might be written to indirectly.
func readsMemory(n Node) bool {
	switch n.Op() {
	case OADD,
		OAND,
		OANDAND,
		OANDNOT,
		OBITNOT,
		OCONV,
		OCONVIFACE,
		OCONVNOP,
		ODIV,
		ODOT,
		ODOTTYPE,
		OLITERAL,
		OLSH,
		OMOD,
		OMUL,
		ONEG,
		ONIL,
		OOR,
		OOROR,
		OPAREN,
		OPLUS,
		ORSH,
		OSUB,
		OXOR:
		return false
	}

	// Be conservative.
	return true
}

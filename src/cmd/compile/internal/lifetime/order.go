// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"internal/abi"
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// The language orders the calls and receive operations of a statement. It
// leaves open when variables are read in relation to them, and in
//
//	return x, f(&x)
//
// that makes a difference. This file follows package walk, whose order
// pass splits a statement in two phases. First it evaluates the calls and
// some other operations in source order and saves their results in
// temporaries. Everything else comes afterwards, in particular all
// remaining uses of variables, dereferences and allocations. By then no
// call is left, so the order within the second phase does not matter.
//
// TestCompiled checks the order that the differential test relies on
// against compiled code.

// prepare performs the first phase for the operands of a statement.
func (b *builder) prepare(list ...ir.Node) {
	for _, n := range list {
		if n != nil {
			b.prepare1(n)
		}
	}
}

func (b *builder) prepare1(n ir.Node) {
	switch n.Op() {
	case ir.OANDAND, ir.OOROR:
		// The right side is a statement of its own, which may not run.
		done := b.newBlock()
		b.cond(n, done, done)
		b.cur = done
		b.ready[n] = none
		return
	case ir.OMAPLIT:
		// Each entry is assigned by a statement of its own.
		b.stmts(n.Init())
		b.save(n)
		return
	}

	b.stmts(n.Init())
	b.prepare(operandsOf(n)...)
	switch n.Op() {
	case ir.OCALLFUNC, ir.OCALLINTER, ir.OAPPEND, ir.OCOPY, ir.OMIN, ir.OMAX, ir.ORECOVER, ir.ORECV,
		ir.ONEW, ir.OMAKESLICE, ir.OMAKEMAP, ir.OMAKECHAN,
		ir.OSLICE, ir.OSLICEARR, ir.OSLICESTR, ir.OSLICE3, ir.OSLICE3ARR,
		ir.OLEN, ir.OCAP, ir.OREAL, ir.OIMAG, ir.OCOMPLEX,
		ir.OSTR2BYTES, ir.OSTR2BYTESTMP, ir.OSTR2RUNES:
		b.save(n)

	case ir.ODOTTYPE, ir.ODOTTYPE2:
		if !types.IsDirectIface(n.Type()) || base.Flag.Cfg.Instrumenting {
			b.save(n)
		}

	case ir.OINDEXMAP:
		n := n.(*ir.IndexExpr)
		b.prepareKey(n, n.X.Type(), n.Index)
		if !n.Assigned && (convertsBytes(n.Index) || base.Flag.Cfg.Instrumenting) {
			b.save(n)
		}

	case ir.OCONVIFACE:
		if x := n.(*ir.ConvExpr).X; boxedByAddress(x.Type()) && !ir.IsAddressable(x) {
			b.save(x)
		}

	case ir.OEQ, ir.ONE:
		n := n.(*ir.BinaryExpr)
		for _, x := range []ir.Node{n.X, n.Y} {
			if t := x.Type(); (t.IsStruct() || t.IsArray()) && !ir.IsAddressable(x) {
				b.save(x)
			}
		}
	}
}

// assignEach makes the assignments of n. The variables lhs have the given
// places.
//
// All values are evaluated first, except that package walk leaves one for
// later if it reads nothing that the assignments before it can change.
// That makes a difference if the evaluation fails, and an earlier
// assignment, or the addition of a map element for the value, can be seen
// from outside.
func (b *builder) assignEach(n ir.Node, lhs []ir.Node, places []place, rhs []ir.Node) {
	var writes ir.AssignmentWrites
	visible := false
	vals, late := make([]Ref, len(rhs)), make([]bool, len(rhs))
	for i, y := range rhs {
		late[i] = (visible || places[i].kind == placeMap) && !b.affected(&writes, y)
		if !late[i] {
			vals[i] = b.value(y)
			if len(rhs) > 1 {
				vals[i] = b.snapshot(vals[i], y.Type(), y)
			}
		}
		switch x, ok := ir.OuterValue(lhs[i]).(*ir.Name); {
		case !ok:
			writes.Record(nil, false)
			visible = true
		case ir.IsBlank(x):
		case x.Class == ir.PPARAMOUT && len(b.defers) != 0:
			writes.Record(x, true)
			visible = true
		default:
			shared := b.shared(x)
			writes.RecordLocal(x, shared)
			visible = visible || shared
		}
	}
	for i, y := range rhs {
		if late[i] {
			b.insert(&places[i], n)
			vals[i] = b.value(y)
		}
		b.assign(places[i], vals[i], y.Type(), n)
	}
}

// affected reports whether writes can change the value of n.
func (b *builder) affected(writes *ir.AssignmentWrites, n ir.Node) bool {
	if _, ok := b.ready[n]; ok {
		return false
	}
	if x, ok := n.(*ir.Name); ok && x.Op() == ir.ONAME {
		return writes.AffectsLocal(x, b.shared(x))
	}
	operands := operandsOf(n)
	if _, ok := b.keys[n]; ok {
		operands = []ir.Node{n.(*ir.IndexExpr).X} // the key has been copied
	}
	return writes.Affects(n) || slices.ContainsFunc(operands, func(x ir.Node) bool { return b.affected(writes, x) })
}

// shared reports whether x can be changed through a pointer, as far as
// package walk knows.
func (b *builder) shared(x *ir.Name) bool {
	switch x.Class {
	case ir.PFUNC:
		return false
	case ir.PEXTERN, ir.PAUTOHEAP:
		return true // PAUTOHEAP is the class of captured variables
	}
	return x.Addrtaken() || b.uses[x]&useCaptured != 0 && !b.byValue(x)
}

// save evaluates n now, for use by the rest of the statement.
func (b *builder) save(n ir.Node) {
	if _, ok := b.ready[n]; !ok {
		b.ready[n] = b.snapshot(b.evaluate(n), n.Type(), n)
	}
}

// operandsOf returns the operands of n without its initializers.
func operandsOf(n ir.Node) []ir.Node {
	var list []ir.Node
	ir.DoChildren(n, func(x ir.Node) bool {
		list = append(list, x)
		return false
	})
	return list[len(n.Init()):]
}

// prepareKey copies the key that n uses for a map of type t if the runtime
// gets its address and it has none, or if it has to be converted through
// memory. The copy is for n only: the key can be a variable, which has the
// same node wherever the function uses it.
func (b *builder) prepareKey(n ir.Node, t *types.Type, key ir.Node) {
	k := t.Key()
	if !k.HasPointers() {
		return // its value does not matter here
	}
	// The runtime has variants for keys that are, or consist of, a single
	// pointer or string.
	fast := t.Elem().Size() <= abi.MapMaxElemBytes && (k.Size() == int64(types.PtrSize) || types.AlgType(k) == types.ASTRING)
	if fast && (k.IsStruct() || k.IsArray()) || !fast && !ir.IsAddressable(key) {
		b.keys[n] = b.snapshot(b.value(key), k, key)
	}
}

// key returns the value of the map key that n uses, which has to be
// prepared.
func (b *builder) key(n, key ir.Node) Ref {
	if r, ok := b.keys[n]; ok {
		return r
	}
	return b.value(key)
}

// convertsBytes reports whether a map key is made by a conversion from
// []byte. A lookup then uses the bytes in place, so it cannot wait.
func convertsBytes(key ir.Node) (yes bool) {
	keyConversions(key, func(*ir.ConvExpr) { yes = true })
	return yes
}

// keyConversions calls f for the conversions from []byte that a map key is
// made of.
func keyConversions(key ir.Node, f func(*ir.ConvExpr)) {
	switch key.Op() {
	case ir.OBYTES2STR:
		f(key.(*ir.ConvExpr))
	case ir.OSTRUCTLIT, ir.OARRAYLIT:
		for _, x := range key.(*ir.CompLitExpr).List {
			keyConversions(elementValue(x), f)
		}
	}
}

// elementValue returns the value of an element of a composite literal.
func elementValue(n ir.Node) ir.Node {
	switch n := n.(type) {
	case *ir.StructKeyExpr:
		return n.Value
	case *ir.KeyExpr:
		return n.Value
	}
	return n
}

// inPlace returns the conversions between string and []byte in fn that may
// use the storage of their operand instead of a copy. Nobody can tell the
// difference, except whoever releases the storage.
//
// Which ones do is up to other passes. Package walk makes no copy where a
// string is only looked at: in comparisons, switches, map operations and
// concatenations that cannot return it. Package ssa does the same for keys
// of map operations. A loop over []byte(s) uses s. All other conversions to
// []byte are up to package escape, which will only see fn after this
// analysis. It uses s if nothing writes to the result and the result does
// not outlive the function. So a conversion that is itself returned, or
// stored outside the variables of the function, always makes a copy.
//
// TestConversions compares this with what the compiler does.
func inPlace(fn *ir.Func) map[ir.Node]bool {
	set := make(map[ir.Node]bool)
	add := func(n ir.Node) {
		if n != nil && (n.Op() == ir.OBYTES2STR || n.Op() == ir.OSTR2BYTES) {
			set[n] = true
		}
	}
	addKey := func(key ir.Node) { keyConversions(key, func(n *ir.ConvExpr) { add(n) }) }

	// outlives has the conversions whose result certainly does.
	outlives := make(map[ir.Node]bool)
	var leave func(ir.Node)
	leave = func(n ir.Node) {
		switch n := n.(type) {
		case *ir.ParenExpr:
			leave(n.X)
		case *ir.CompLitExpr:
			for _, x := range n.List {
				leave(elementValue(x))
			}
		case *ir.AddrExpr:
			if n.Op() == ir.OPTRLIT {
				leave(n.X)
			}
		case *ir.ConvExpr:
			switch n.Op() {
			case ir.OSTR2BYTES:
				outlives[n] = true
			case ir.OCONVNOP, ir.OCONVIFACE:
				leave(n.X)
			}
		}
	}
	assign := func(x, y ir.Node) {
		if x, ok := ir.OuterValue(x).(*ir.Name); !ok || x.Class == ir.PEXTERN || x.Class == ir.PPARAMOUT {
			leave(y)
		}
	}

	ir.VisitList(fn.Body, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.ConvExpr:
			if n.Op() == ir.OSTR2BYTES && base.Debug.ZeroCopy != 0 {
				add(n)
			}
		case *ir.RangeStmt:
			add(n.X)
		case *ir.BinaryExpr:
			if n.Op().IsCmp() {
				add(n.X)
				add(n.Y)
			}
		case *ir.SwitchStmt:
			add(n.Tag)
		case *ir.IndexExpr:
			if n.Op() == ir.OINDEXMAP && !n.Assigned {
				addKey(n.Index)
			}
		case *ir.AddStringExpr:
			if slices.ContainsFunc(n.List, isText) {
				for _, x := range n.List {
					add(x)
				}
			}
		case *ir.CallExpr:
			if n.Op() == ir.ODELETE {
				addKey(n.Args[1])
			}

		case *ir.ReturnStmt:
			for _, x := range n.Results {
				leave(x)
			}
		case *ir.SendStmt:
			leave(n.Value)
		case *ir.AssignStmt:
			if n.Y != nil {
				assign(n.X, n.Y)
			}
		case *ir.AssignListStmt:
			if n.Op() == ir.OAS2 {
				for i, x := range n.Lhs {
					assign(x, n.Rhs[i])
				}
			}
		}
	})
	for n := range outlives {
		delete(set, n)
	}
	return set
}

// isText reports whether n is a constant string that is not empty.
func isText(n ir.Node) bool { return n.Op() == ir.OLITERAL && ir.StringVal(n) != "" }

// boxedByAddress reports whether converting a value of the concrete type t
// to an interface passes the address of the value to the runtime.
func boxedByAddress(t *types.Type) bool {
	if t.IsInterface() || types.IsDirectIface(t) || !t.HasPointers() {
		return false
	}
	c := t.SoleComponent()
	return c == nil || !c.IsString() && !c.IsSlice()
}

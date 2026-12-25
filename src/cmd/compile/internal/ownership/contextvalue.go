// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Context data and cancellation have different identities. WithValue
// adds one immutable entry without forking the signal. A cancellation
// child inherits the entries visible at its birth, never those of a
// sibling that happens to share the same signal.
type contextEntry struct {
	parent *contextEntry
	key    ir.Node
	value  *ir.Name // nil denotes an untyped nil, which still shadows ancestors
}

func (p *contextPlan) entries(n ir.Node) *contextEntry {
	if source := detachedParent(n); source != nil {
		return p.entries(source)
	}
	x, _ := n.(*ir.Name)
	return p.data[x]
}

// Only discard keys for which both evaluation and comparison are
// effect-free. A named key is distinct from its underlying type.
func contextKey(n ir.Node) ir.Node {
	if !n.Type().IsEmptyInterface() {
		return nil
	}
	key := concreteArgument(n, n.Type(), true)
	if key == nil || len(key.Init()) != 0 {
		return nil
	}
	switch v := key.(type) {
	case *ir.BasicLit:
		if scalar(v.Type()) || v.Type().IsString() {
			return v
		}
	case *ir.CompLitExpr:
		if v.Op() == ir.OSTRUCTLIT && EmptyStruct(v.Type()) && len(v.List) == 0 && v.Prealloc == nil {
			return v
		}
	}
	return nil
}

func (p *contextPlan) withValue(call *ir.CallExpr, x *ir.Name) (contextBinding, bool) {
	if !frameOperation(call) || call.Reshape || len(call.Args) != 3 {
		return contextBinding{}, false
	}
	parent := p.parent(call.Args[0])
	key := contextKey(call.Args[1])
	if parent == nil || key == nil {
		return contextBinding{}, false
	}
	entry := &contextEntry{parent: p.entries(call.Args[0]), key: key}
	var binding contextBinding
	arg := call.Args[2]
	if arg.Op() != ir.ONIL || len(arg.Init()) != 0 {
		value := concreteArgument(arg, arg.Type(), false)
		if value == nil || !packageField(value.Type()) {
			return contextBinding{}, false
		}
		// Even a shadowed or never-read value must be evaluated exactly
		// once, in the declaring goroutine, before any later mutation.
		as := ir.NewAssignStmt(arg.Pos(), nil, value)
		entry.value = bindOwnerSlot(p.fn, as, value.Type())
		binding.init = ir.Nodes{typecheck.Stmt(as)}
	}
	p.values[x], p.data[x] = parent, entry
	return binding, true
}

// A nil slot with ok=true is a proven miss. Do not treat an unknown
// receiver, key, or method as an absent value.
func (p *contextPlan) lookup(n ir.Node) (slot *ir.Name, ok bool) {
	c, ok := n.(*ir.CallExpr)
	if !ok || c.GoDefer || c.IsDDD || c.DeferAt != nil || c.RType != nil || len(c.KeepAlive) != 0 || c.Reshape || c.Op() != ir.OCALLINTER || len(c.Args) != 1 || !c.Type().IsEmptyInterface() {
		return nil, false
	}
	sel, ok := c.Fun.(*ir.SelectorExpr)
	if !ok || !contextMethod(sel, "Value") {
		return nil, false
	}
	receiver := contextReceiver(c, sel)
	if p.parent(receiver) == nil {
		return nil, false
	}
	key := contextKey(c.Args[0])
	if key == nil {
		return nil, false
	}
	for e := p.entries(receiver); e != nil; e = e.parent {
		if !types.IdenticalStrict(e.key.Type(), key.Type()) {
			continue
		}
		if EmptyStruct(key.Type()) || constant.Compare(key.Val(), token.EQL, e.key.Val()) {
			return e.value, true
		}
	}
	return nil, true
}

func (p *contextPlan) readValue(as *ir.AssignListStmt, dead *discardedLocals) {
	if as.Op() != ir.OAS2 || len(as.Rhs) != 2 || !guardPair(p.fn, as, false) {
		return
	}
	test := guardedAssertion(p.fn, as)
	if test == nil || !packageField(test.Type()) {
		return
	}
	slot, ok := p.lookup(test.X)
	if !ok {
		return
	}
	if slot != nil && types.IdenticalStrict(slot.Type(), test.Type()) {
		slot = captureLocal(p.fn, slot)
	}
	selectAssertion(as, slot, dead)
}

func (p *contextPlan) assertedValue(test *ir.TypeAssertExpr) ir.Node {
	if test.Op() != ir.ODOTTYPE || len(test.Init()) != 0 || test.ITab != nil || test.Descriptor != nil || test.UseNilPanic || test.Type().IsInterface() {
		return nil
	}
	slot, ok := p.lookup(test.X)
	if !ok {
		return nil
	}
	if slot == nil || !types.IdenticalStrict(slot.Type(), test.Type()) {
		reject(test, "context value assertion would panic")
		return nil
	}
	return captureLocal(p.fn, slot)
}

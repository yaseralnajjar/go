// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A call can take the address of a named value implicitly. Its
// storage must satisfy the same lifetime proof as an explicit pointer.
func receiverBinding(n ir.Node) *ir.Name {
	if a, ok := n.(*ir.AddrExpr); ok && a.Op() == ir.OADDR && len(a.Init()) == 0 && a.Prealloc == nil {
		n = a.X
	}
	x, _ := n.(*ir.Name)
	return x
}

// A fresh receiver in a reusable frame has a different identity on
// every invocation. Keep the real pointer as the first parameter.
// Nested calls reborrow it. No invocation uses a package storage cell.
func (p *syncMethods) localMethod(sel *ir.SelectorExpr, arg ir.Node) *ir.Func {
	x := receiverBinding(arg)
	if x == nil || !p.fresh.Has(x) || sel.Selection == nil || sel.Prealloc != nil || len(sel.Init()) != 0 {
		return nil
	}
	name := ir.MethodExprName(sel)
	if name == nil || !p.methods[name.Func] || !types.Identical(arg.Type(), name.Type().Recv().Type) {
		return nil
	}
	p.used.Add(x)
	if fn := p.local[name.Func]; fn != nil {
		return fn
	}
	fn := p.read(p.pkg, name.Func)
	recv := p.receiver(fn, name.Func)
	if recv == nil {
		reject(sel, "cannot verify borrowed synchronization receiver")
		return nil
	}
	p.local[name.Func] = fn
	p.fresh.Add(recv)
	p.used.Add(recv)
	p.pkg.OwnershipLocalReceivers.Add(recv)
	markTemplate(p.pkg, name.Func)
	return fn
}

// Account for every use, including hidden operands. A receiver may be
// reborrowed by another instance or projected to an ordinary data field.
// Only a checked mutex call may address the lock itself.
func (p *syncMethods) verifyLocalMethods() {
	uses := make(map[*ir.Name]int)
	for _, fn := range p.pkg.Funcs {
		if p.original(fn) {
			continue
		}
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			switch v := n.(type) {
			case *ir.Name:
				if v.Op() == ir.ONAME && p.used.Has(v.Canonical()) {
					uses[v.Canonical()]++
				}
			case *ir.Decl:
				if p.used.Has(v.X) {
					uses[v.X]--
				}
			case *ir.AssignStmt:
				if x, ok := v.X.(*ir.Name); ok && p.used.Has(x) && recordDecl(v, x) && x.Class == ir.PAUTO {
					uses[x]--
				}
			case *ir.GoDeferStmt:
				if v.Op() == ir.OGO {
					if call, ok := v.Call.(*ir.CallExpr); ok && len(call.Args) > 0 {
						if x := receiverBinding(call.Args[0]); p.used.Has(x) {
							reject(v, "cannot launch with a borrowed synchronization receiver")
						}
					}
				}
			case *ir.CallExpr:
				if lock, _ := mutexTarget(v); localSyncReceiver(lock.root) && lock.root.Curfn == fn && lock.field != nil {
					uses[lock.root]--
				}
				if target := directTarget(v); target != nil && len(target.Dcl) != 0 && p.pkg.OwnershipLocalReceivers.Has(target.Dcl[0]) && len(v.Args) > 0 {
					if x := receiverBinding(v.Args[0]); p.used.Has(x) && x.Curfn == fn {
						uses[x]--
					}
				}
			case *ir.SelectorExpr:
				if x, ok := v.X.(*ir.Name); ok && p.used.Has(x) && x.Curfn == fn && directReceiverField(v, x) && sharedField(v.Type()) {
					uses[x]--
				}
			}
			return ir.DoChildrenWithHidden(n, visit)
		}
		ir.DoChildrenWithHidden(fn, visit)
	}
	for x, n := range uses {
		if n != 0 {
			reject(x, "borrowed synchronization receiver requires a direct method call or field access")
		}
	}
}

// Resolve a single field without following any stored pointer.
func directReceiverField(n ir.Node, x *ir.Name) bool {
	f, ok := n.(*ir.SelectorExpr)
	if !ok || f.X != x || f.Selection == nil || len(f.Init()) != 0 || f.Prealloc != nil {
		return false
	}
	t, op := x.Type(), ir.ODOT
	if t.IsPtr() {
		t, op = t.Elem(), ir.ODOTPTR
	}
	return f.Op() == op && t.IsStruct() && slices.Contains(t.Fields(), f.Selection) &&
		types.Identical(f.Type(), f.Selection.Type)
}

func localSyncReceiver(x *ir.Name) bool {
	return x != nil && x.Class == ir.PPARAM && !x.IsClosureVar() && !x.Addrtaken() && typecheck.Target != nil && typecheck.Target.OwnershipLocalReceivers.Has(x)
}

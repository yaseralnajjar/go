// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A guarded record can retain previous versions through fields of
// its own pointer type. Keep addresses out of the copied representation.
// The projection analysis separately checks every use and every link.
func snapshotType(t *types.Type) bool {
	if t == nil || !t.IsPtr() || t.Sym() != nil || t.HasShape() || !t.Elem().IsStruct() || t.Elem().Size() == 0 || syncLeaf(t.Elem()) {
		return false
	}
	for _, f := range t.Elem().Fields() {
		if f.Sym.IsBlank() || !scalar(f.Type) && !types.Identical(f.Type, t) {
			return false
		}
	}
	return true
}

// Expose the publication order and the exact point of a guarded read
// before splitting the receiver into cells. A fresh frame gives every
// creation a distinct site even when the same method is called twice.
func (p *syncMethods) exposeSnapshots(in *receiverInputs) {
	keys := make(map[*ir.Func]syncMethodKey)
	for key, fn := range p.instances {
		if key.method.Pragma != 0 || fn.Type().NumResults() > 1 || !ir.Any(fn, func(n ir.Node) bool {
			sel, ok := n.(*ir.SelectorExpr)
			return ok && sel.Op() == ir.ODOT && snapshotType(sel.Type()) && sel.X == key.root
		}) {
			continue
		}
		keys[fn] = key
	}
	if len(keys) == 0 {
		return
	}
	for _, caller := range p.pkg.Funcs {
		if !frameMain(caller) && caller.ClosureParent == nil {
			continue
		}
		writes := indexOracle(caller)
		ir.WithFunc(caller, func() {
			rewriteStatements(caller, func(n ir.Node) ir.Nodes {
				as, _ := n.(*ir.AssignStmt)
				if as != nil {
					if x := recordLocal(caller, as); x == nil || !as.Def || as.X != x || x.Defn != as || as.Op() != ir.OAS || !recordDecl(as, x) {
						return nil
					}
					n = as.Y
				}
				call, ok := n.(*ir.CallExpr)
				if !ok {
					return nil
				}
				target := directTarget(call)
				key, ok := keys[target]
				if !ok || (as != nil) != (target.Type().NumResults() == 1) || !channelArguments(caller, target, call, writes()) {
					return nil
				}
				if as != nil && (!snapshotType(call.Type()) || target.Type().Result(0).Sym != nil) {
					return nil
				}
				fn := p.frame(key, target, in)
				if fn == nil || len(fn.Body) == 0 || !frameParameters(fn) {
					return nil
				}
				// Expand straight-line leaf frames only. Control-flow joins
				// across a call would require their own publication proof.
				if slices.ContainsFunc(fn.Dcl, func(x *ir.Name) bool { return x.Class == ir.PAUTO }) {
					return nil
				}
				body := fn.Body
				var result ir.Node
				if as != nil {
					last := len(body) - 1
					ret, ok := body[last].(*ir.ReturnStmt)
					if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
						return nil
					}
					result = ret.Results[0]
					// Keep the assignment under the lock when lowering a defer.
					body[last] = as
				}
				for _, stmt := range body {
					switch stmt.Op() {
					case ir.ODEFER:
					case ir.OCALLFUNC:
						if _, op := mutexTarget(stmt); op == "" {
							return nil
						}
					case ir.OAS:
					default:
						return nil
					}
				}
				lowerDeferredUnlock(fn)
				if slices.ContainsFunc(fn.Body, func(stmt ir.Node) bool { return stmt.Op() == ir.ODEFER }) {
					return nil
				}
				if as != nil {
					as.Y = result
				}
				return bindFrameArguments(caller, fn, call, fn.Body)
			})
		})
	}
	discardUnreferenced(p.pkg, func(fn *ir.Func) bool { _, ok := keys[fn]; return ok })
}

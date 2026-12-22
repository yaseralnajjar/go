// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A fresh pointer to a record is always a non-nil error. If constructing
// it has no effects, the caller need only receive that bit, provided no
// user observes the payload. In particular, never elide a field initializer
// that calls user code, can panic or dereferences a borrow.
func errorRecord(fn *ir.Func, n ir.Node) *ir.CompLitExpr {
	conv, ok := n.(*ir.ConvExpr)
	if !ok || conv.Op() != ir.OCONVIFACE || conv.Type() != types.ErrorType {
		return nil
	}
	addr, ok := conv.X.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || addr.X.Op() != ir.OSTRUCTLIT {
		return nil
	}
	s := initializerScope{fn: fn}
	for _, field := range addr.X.(*ir.CompLitExpr).List {
		key, ok := field.(*ir.StructKeyExpr)
		if !ok {
			return nil
		}
		t := key.Field.Type
		if t != types.ErrorType && !scalar(t) && !t.IsString() {
			return nil
		}
		x, ok := key.Value.(*ir.Name)
		_, sentinel := sentinelName(key.Value)
		if !ok || x.Class != ir.PAUTO && !sentinel {
			continue
		}
		if !sentinel && x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() {
			return nil
		}
		if s.locals == nil {
			s.locals = make(map[*ir.Name]bool)
		}
		s.locals[x] = true
	}
	if !s.value(n) {
		return nil
	}
	return addr.X.(*ir.CompLitExpr)
}

type errorModes map[ir.Node]ir.OwnershipErrorMode

// Infer the weakest available representation of each error slot before
// changing any signatures. An edge means a value can be copied, including
// across a backedge or a package boundary. A function denotes its trailing
// result. Assignments union the possible sources even for parallel copies.
func (p errorPlan) inferErrorModes(pkg *ir.Package) {
	changed, limited := p.changed, p.limited
	if len(limited) == 0 {
		return
	}
	users := make(map[ir.Node][]ir.Node)
	flow := func(dst, src ir.Node) {
		switch v := src.(type) {
		case *ir.CallExpr:
			if !directErrorCall(v) {
				return
			}
			src = errorTarget(v)
		case *ir.Name:
			if v.Type() != types.ErrorType {
				return
			}
		default:
			return
		}
		users[src] = append(users[src], dst)
	}
	for _, fn := range pkg.Funcs {
		if changed[fn] {
			if output := errorOutput(fn); output != nil {
				flow(fn, output)
			}
		}
		ir.Visit(fn, func(n ir.Node) {
			switch v := n.(type) {
			case *ir.AssignStmt:
				if v.X.Type() == types.ErrorType {
					flow(v.X, v.Y)
				}
			case *ir.AssignListStmt:
				// The reader also emits multi-result calls as an
				// inner assignment to temporaries and an outer copy.
				for i, dst := range v.Lhs {
					if dst.Type() != types.ErrorType {
						continue
					}
					if len(v.Rhs) == len(v.Lhs) {
						flow(dst, v.Rhs[i])
					} else if len(v.Rhs) == 1 && i == len(v.Lhs)-1 {
						flow(dst, v.Rhs[0])
					}
				}
			case *ir.ReturnStmt:
				if changed[fn] && len(v.Results) != 0 {
					last := v.Results[len(v.Results)-1]
					if cause, ok := p.records[last]; ok {
						flow(fn, cause)
					} else {
						flow(fn, last)
					}
				}
			}
		})
	}
	queue := make([]ir.Node, 0, len(limited))
	for n := range limited {
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, dst := range users[n] {
			if limited[dst] < limited[n] {
				limited[dst] = limited[n]
				queue = append(queue, dst)
			}
		}
	}
}

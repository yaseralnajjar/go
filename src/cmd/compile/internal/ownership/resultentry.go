// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
)

// A wrapper may always select one implementation of a more general
// operation. Specialize the entry test before walking the package's
// dependency graph. The original declaration remains available to
// other callers. Both versions receive normal ownership checking.
func specializeForwarders(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	type edge struct {
		target *ir.Func
		then   bool
	}
	instances := make(map[edge]*ir.Func)
	for _, wrapper := range pkg.Funcs {
		if !concreteBody(wrapper) || len(wrapper.Body) != 1 {
			continue
		}
		v := singleReturn(wrapper.Body[0])
		target := directTarget(v)
		if target == nil || target == wrapper || !freshStringType(target.Type()) || !concreteBody(target) || target.Pragma != 0 || target.Type().IsVariadic() || !tailFrame(target) {
			continue
		}
		call := directRecordCall(v, target)
		if call == nil || len(call.Fun.Init()) != 0 {
			continue
		}
		taken, ok := entryChoice(target, call.Args)
		if !ok {
			continue
		}
		key := edge{target, taken}
		fn := instances[key]
		if fn == nil {
			fn = readFrame(pkg, target, read)
			if fn == nil || !tailFrame(fn) {
				continue
			}
			if again, ok := entryChoice(fn, call.Args); !ok || again != taken {
				continue
			}
			branch := fn.Body[0].(*ir.IfStmt)
			body := branch.Body
			if !taken {
				body = branch.Else
			}
			fn.Body = body
			pkg.Funcs = append(pkg.Funcs, fn)
			instances[key] = fn
		}
		call.Fun = fn.Nname
	}
}

// Require the selected arm to return without executing the suffix.
// Only a literal argument and an unchanged input can remove a test.
func entryChoice(fn *ir.Func, args ir.Nodes) (bool, bool) {
	if len(fn.Body) == 0 {
		return false, false
	}
	branch, ok := fn.Body[0].(*ir.IfStmt)
	if !ok || len(branch.Init()) != 0 {
		return false, false
	}
	cmp, ok := branch.Cond.(*ir.BinaryExpr)
	if !ok || len(cmp.Init()) != 0 || len(cmp.Y.Init()) != 0 || !ir.IsConst(cmp.Y, constant.Int) {
		return false, false
	}
	i := rangeParam(fn, cmp.X)
	if i < 0 || i >= len(args) || len(args[i].Init()) != 0 || !ir.IsConst(args[i], constant.Int) {
		return false, false
	}
	taken, ok := compareConstants(cmp.Op(), args[i], cmp.Y)
	if !ok {
		return false, false
	}
	arm := branch.Body
	if !taken {
		arm = branch.Else
	}
	return taken, len(arm) > 0 && arm[len(arm)-1].Op() == ir.ORETURN
}

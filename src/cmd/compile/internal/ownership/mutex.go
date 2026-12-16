// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Keep the checked ABI private. Only the standard sync package can
// declare these operations. Each borrows and modifies one 32-bit word.
func installMutexOperation(fn *ir.Func, e *effects) {
	name := ""
	switch fn.Sym().Name {
	case "lock":
		name = "ownershipMutexLock"
	case "unlock":
		name = "ownershipMutexUnlock"
	case "rwlock":
		name = "ownershipRWMutexLock"
	case "rlock":
		name = "ownershipRWMutexRLock"
	case "rwunlock":
		name = "ownershipRWMutexUnlock"
	case "runlock":
		name = "ownershipRWMutexRUnlock"
	default:
		reject(fn, "unknown mutex operation")
		return
	}
	op := typecheck.LookupRuntime(name)
	sig := fn.Type()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || fn.Pragma != ir.Noescape ||
		sig.Recv() != nil || sig.HasShape() || !types.Identical(sig, op.Type()) {
		reject(fn, "invalid mutex operation")
		return
	}
	var args ir.Nodes
	for _, param := range sig.Params() {
		p, ok := param.Nname.(*ir.Name)
		if !ok || p == nil || ir.IsBlank(p) || p.Curfn != fn {
			reject(fn, "expected mutex operation parameter")
			return
		}
		if p.Type().IsPtr() {
			e.pass(p, nil)
		}
		args.Append(p)
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		call := typecheck.Call(fn.Pos(), op, args, false)
		fn.Body = ir.Nodes{call}
		if sig.NumResults() != 0 {
			fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), fn.Body))}
		}
	})
}

// A shared mutex must have one stable address. No copy, pointer alias
// or indirect call may outlive the checked critical section.
func mutexType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync" && (t.Sym().Name == "Mutex" || t.Sym().Name == "RWMutex")
}

func mutexCall(n ir.Node) (*ir.Name, string) {
	call, ok := n.(*ir.CallExpr)
	if !ok || len(call.Args) != 1 || len(call.Init()) != 0 {
		return nil, ""
	}
	x, op := syncReceiver(call)
	if x == nil || !mutexType(x.Type()) {
		return nil, ""
	}
	return x, op
}

// The scheduler can hand a worker back to g0 at a channel operation.
// A mutex holder must run straight through to the release. Restrict the
// region to scalar assignments with no calls, traps or control transfers.
// Check every occurrence of a protected global, including in helpers.
type mutexAudit struct {
	startup bool
	uses    map[*ir.Name]int
	guards  map[*ir.Name]*ir.Name
	calls   map[*ir.CallExpr]bool
}

// The audit sees all accesses only for a private value. A lock in
// one package cannot establish a discipline for its importers.
func guardableValue(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg &&
		!types.IsExported(x.Sym().Name) && packageValue(x)
}

func auditMutexes(pkg *ir.Package) map[*ir.Name]*ir.Name {
	a := mutexAudit{
		uses:   make(map[*ir.Name]int),
		guards: make(map[*ir.Name]*ir.Name),
		calls:  make(map[*ir.CallExpr]bool),
	}
	for _, fn := range pkg.Funcs {
		// As in publishedValues, initializers run before any launch.
		// Still audit lock pairing and every non-initializer helper.
		a.startup = slices.Contains(pkg.Inits, fn)
		a.list(fn.Body)
		var visit func(ir.Node, ir.Node) bool
		visit = func(n, parent ir.Node) bool {
			switch v := n.(type) {
			case *ir.Name:
				if v.Op() == ir.ONAME && (mutexType(v.Type()) || !a.startup && guardableValue(v)) {
					if decl, ok := parent.(*ir.Decl); ok && decl.X == v {
						return false
					}
					if as, ok := parent.(*ir.AssignStmt); ok && as.X == v && as.Y == nil && v.Class == ir.PAUTO && mutexType(v.Type()) {
						return false
					}
					a.uses[v]++
				}
				return false
			case *ir.CallExpr:
				var target *ir.Func
				if sel, ok := v.Fun.(*ir.SelectorExpr); ok && sel.Op() == ir.OMETHEXPR {
					if name := ir.MethodExprName(sel); name != nil {
						target = name.Func
					}
				} else {
					target = directTarget(v)
				}
				if target != nil && target.Sym().Pkg != nil && target.Sym().Pkg.Path == "sync" && !a.calls[v] {
					reject(v, "mutex operation outside a balanced critical section")
				}
			case *ir.BlockStmt:
				a.list(v.List)
			case *ir.ForStmt:
				a.list(v.Body)
			case *ir.RangeStmt:
				a.list(v.Body)
			case *ir.IfStmt:
				if x, op := mutexCall(v.Cond); op == "TryLock" || op == "TryRLock" {
					a.section(x, v.Cond, v.Body, op == "TryRLock")
				} else {
					a.list(v.Body)
				}
				a.list(v.Else)
			case *ir.CaseClause:
				a.list(v.Body)
			case *ir.CommClause:
				a.list(v.Body)
			}
			return ir.DoChildrenWithHidden(n, func(c ir.Node) bool { return visit(c, n) })
		}
		for _, n := range fn.Body {
			visit(n, nil)
		}
	}
	for x, n := range a.uses {
		if n != 0 && (mutexType(x.Type()) || a.guards[x] != nil) {
			reject(x, "mutex or protected variable used outside its critical section")
		}
	}
	return a.guards
}

func (a *mutexAudit) list(body ir.Nodes) {
	for i, n := range body {
		if x, op := mutexCall(n); op == "Lock" || op == "RLock" {
			a.section(x, n, body[i+1:], op == "RLock")
		}
	}
}

func (a *mutexAudit) section(x *ir.Name, start ir.Node, body ir.Nodes, read bool) {
	release := "Unlock"
	if read {
		release = "RUnlock"
	}
	for _, stmt := range body {
		if y, op := mutexCall(stmt); op == release && x == y {
			a.calls[start.(*ir.CallExpr)] = true
			a.calls[stmt.(*ir.CallExpr)] = true
			a.uses[x] -= 2
			return
		}
		if !a.assignment(x, stmt, read) {
			reject(stmt, "critical section requires nonblocking scalar assignments and matching unlock")
			return
		}
	}
	reject(start, "missing mutex unlock")
}

func (a *mutexAudit) assignment(lock *ir.Name, n ir.Node, read bool) bool {
	if len(n.Init()) != 0 {
		if as, ok := n.(*ir.AssignStmt); !ok || !as.Def || len(n.Init()) != 1 {
			return false
		}
		decl, ok := n.Init()[0].(*ir.Decl)
		if !ok || decl.X != n.(*ir.AssignStmt).X {
			return false
		}
	}
	var expr func(ir.Node) bool
	expr = func(n ir.Node) bool {
		if n == nil || len(n.Init()) != 0 || n.Type() == nil || !scalar(n.Type()) {
			return false
		}
		switch v := n.(type) {
		case *ir.Name:
			if v.Class == ir.PEXTERN {
				return a.access(lock, v)
			}
			return (v.Class == ir.PAUTO || v.Class == ir.PPARAM || v.Class == ir.PPARAMOUT) && !v.IsClosureVar() && !v.Addrtaken()
		case *ir.SelectorExpr, *ir.IndexExpr:
			// A fixed path to a scalar in a private record cannot
			// call, trap or hide another access. Protect the whole
			// record, including overlapping stores and sibling fields.
			x, ok := ir.OuterValue(n).(*ir.Name)
			return ok && x.Type().IsStruct() && projectionRange(n, x).root == x && a.access(lock, x)
		case *ir.BasicLit:
			return true
		case *ir.BinaryExpr:
			return mutexOp(v.Op()) && expr(v.X) && expr(v.Y)
		}
		return false
	}
	// A reader can compute a local result but must never store to
	// shared state. Check the root even for a field or element store.
	assign := func(x, y ir.Node) bool {
		if read {
			dst, ok := x.(*ir.Name)
			if !ok || dst.Class == ir.PEXTERN {
				return false
			}
		}
		return expr(x) && expr(y)
	}
	switch s := n.(type) {
	case *ir.AssignStmt:
		return assign(s.X, s.Y)
	case *ir.AssignOpStmt:
		return mutexOp(s.AsOp) && assign(s.X, s.Y)
	}
	return false
}

func (a *mutexAudit) access(lock, x *ir.Name) bool {
	if lock.Class != ir.PEXTERN || !guardableValue(x) {
		return false
	}
	if a.startup {
		return true
	}
	if prev := a.guards[x]; prev != nil && prev != lock {
		return false
	}
	a.guards[x] = lock
	a.uses[x]--
	return true
}

func mutexOp(op ir.Op) bool {
	switch op {
	case ir.OADD, ir.OSUB, ir.OMUL, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		return true
	}
	return false
}

// Move a deferred unlock to the end of a straight-line tail. The checked
// receiver has a fixed address, so saving a second pointer is unnecessary.
// Evaluate the return value under the lock. The section audit still has
// to prove that no intervening assignment can panic or suspend.
func lowerDeferredUnlock(fn *ir.Func) {
	for i, n := range fn.Body {
		d, ok := n.(*ir.GoDeferStmt)
		if !ok || i == 0 || d.Op() != ir.ODEFER || d.DeferAt != nil || len(d.Init()) != 0 {
			continue
		}
		x, acquire := mutexCall(fn.Body[i-1])
		y, release := mutexCall(d.Call)
		if x == nil || x != y || !(acquire == "Lock" && release == "Unlock" || acquire == "RLock" && release == "RUnlock") {
			continue
		}
		tail := fn.Body[i+1:]
		var ret *ir.ReturnStmt
		if len(tail) > 0 {
			ret, _ = tail[len(tail)-1].(*ir.ReturnStmt)
			if ret != nil {
				if len(ret.Init()) != 0 || len(ret.Results) > 1 || len(ret.Results) == 1 && !scalar(ret.Results[0].Type()) {
					return
				}
				tail = tail[:len(tail)-1]
			}
		}
		for _, stmt := range tail {
			switch stmt.(type) {
			case *ir.AssignStmt, *ir.AssignOpStmt:
			default:
				return
			}
		}
		body := append(fn.Body[:i], tail...)
		if ret != nil && len(ret.Results) == 1 {
			v := ret.Results[0]
			tmp := typecheck.TempAt(v.Pos(), fn, v.Type())
			body = append(body, typecheck.Stmt(ir.NewAssignStmt(v.Pos(), tmp, v)))
			ret.Results[0] = tmp
		}
		body = append(body, d.Call)
		if ret != nil {
			body = append(body, ret)
		}
		fn.Body = body
		return
	}
}

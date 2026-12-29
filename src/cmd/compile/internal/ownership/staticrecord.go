// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func staticRecord(x *ir.Name) bool {
	return x != nil && x.Class == ir.PEXTERN && typecheck.Target != nil && typecheck.Target.PackageOwnership != nil && typecheck.Target.OwnershipStaticRecords.Has(x)
}

func staticRecordType(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Sym() != nil && x.Sym().Pkg != nil && types.IsExported(x.Sym().Name) &&
		x.Sym().Linkname == "" && x.Embed == nil && !x.Addrtaken() && x.Type() != nil && pointer(x.Type()) &&
		x.Type().Elem().IsStruct() && packageField(x.Type().Elem())
}

// ImportStaticRecord checks the source declaration against the exported
// promise. The linker checks the address and its backing data separately.
func ImportStaticRecord(pkg *ir.Package, x *ir.Name) bool {
	if !staticRecordType(x) || x.Sym().Pkg == types.LocalPkg {
		return false
	}
	pkg.OwnershipStaticRecords.Add(x)
	return true
}

// An exported pointer retains its original identity. Only the compiler's
// package initializer can establish the binding. Restrict candidates to
// constant struct literals so that staticinit supplies the entire object
// before any Go code runs. Check all transfers as read-only borrows.
func collectStaticRecords(pkg *ir.Package) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS || len(as.Init()) != 0 || as.Y == nil {
				continue
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Defn != as || !staticRecordType(x) || x.Sym().Pkg != types.LocalPkg || x.Type() != as.Y.Type() {
				continue
			}
			if lit := literalInitializer(as.Y); lit != nil && constantElements(lit) {
				pkg.OwnershipStaticRecords.Add(x)
			}
		}
	}
}

// A method can require an initialized handle, as in
//
//	if h.key == 0 { panic("uninitialized") }
//
// Only the declaring package sees the initializers. Prove the guard
// false for every published record of this type, then require callers
// (including importers) to use precisely that set. A record with the
// same type but declared by another package has no such guarantee.
func checkStaticReceivers(pkg *ir.Package, funcs []*ir.Func) {
	if len(pkg.OwnershipStaticRecords) == 0 {
		return
	}
	for _, fn := range funcs {
		recv := fn.Type().Recv()
		if recv == nil || !pointer(recv.Type) || !recv.Type.Elem().IsStruct() || recv.Type.Elem().Sym() == nil ||
			recv.Type.Elem().Sym().Pkg != types.LocalPkg || len(fn.Body) < 2 || !supportedMethod(fn) {
			continue
		}
		key := nonzeroReceiverKey(fn.Body[0], recv)
		if key == nil || !publishedNonzero(pkg, recv.Type, key) {
			continue
		}
		fact := pkg.OwnershipSummaries[fn]
		fact.StaticReceiver = true
		saveSummary(pkg, fn, fact)
		fn.Body = fn.Body[1:]
	}
}

func nonzeroReceiverKey(stmt ir.Node, recv *types.Field) *types.Field {
	guard, ok := stmt.(*ir.IfStmt)
	if !ok || len(guard.Init()) != 0 || len(guard.Else) != 0 || len(guard.Body) != 1 {
		return nil
	}
	b, ok := guard.Cond.(*ir.BinaryExpr)
	if !ok || b.Op() != ir.OEQ || len(b.Init()) != 0 || len(b.X.Init()) != 0 || len(b.Y.Init()) != 0 ||
		!ir.IsConst(b.Y, constant.Int) || constant.Sign(b.Y.Val()) != 0 {
		return nil
	}
	field, ok := b.X.(*ir.SelectorExpr)
	if !ok || field.Op() != ir.ODOTPTR || field.X != recv.Nname || !field.Type().IsInteger() || field.Selection == nil {
		return nil
	}
	fail, ok := guard.Body[0].(*ir.UnaryExpr)
	if !ok || fail.Op() != ir.OPANIC || len(fail.Init()) != 0 {
		return nil
	}
	msg, ok := fail.X.(*ir.ConvExpr)
	if !ok || msg.Op() != ir.OCONVIFACE || len(msg.Init()) != 0 || !ir.IsConst(msg.X, constant.String) || len(msg.X.Init()) != 0 {
		return nil
	}
	return field.Selection
}

func publishedNonzero(pkg *ir.Package, t *types.Type, key *types.Field) bool {
	found := false
	for x := range pkg.OwnershipStaticRecords {
		if x.Sym().Pkg != types.LocalPkg || !types.Identical(x.Type(), t) {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok {
			return false
		}
		lit := literalInitializer(as.Y)
		if lit == nil {
			return false
		}
		v := literalField(lit, key)
		if v == nil || !ir.IsConst(v, constant.Int) || constant.Sign(v.Val()) == 0 {
			return false
		}
		found = true
	}
	return found
}

func validStaticReceiver(fn *ir.Func, fact ir.OwnershipSummary) bool {
	t := fn.Type().Recv().Type
	return pointer(t) && t.Elem().IsStruct() && t.Elem().Sym() != nil && t.Elem().Sym().Pkg == fn.Sym().Pkg &&
		readsParam(fact.ReadOnly, 0)
}

// An interface specialization can pass the original handle through
// several private frames. Check every incoming edge of each forwarded
// parameter. An indirect use, a cycle, or a mutable binding loses proof.
type receiverProof struct {
	calls  map[*ir.Func][]*ir.CallExpr
	proven map[*ir.Name]bool
	uses   []*ir.CallExpr
}

func (p *receiverProof) record(fn *ir.Func, call *ir.CallExpr, static bool) {
	if static {
		p.uses = append(p.uses, call)
	}
	if fn.Sym().Pkg == types.LocalPkg && fn.Type().Recv() == nil {
		if p.calls == nil {
			p.calls = make(map[*ir.Func][]*ir.CallExpr)
		}
		p.calls[fn] = append(p.calls[fn], call)
	}
}

func (p receiverProof) verify(pkg *ir.Package) {
	if len(p.uses) == 0 {
		return
	}
	p.proven = make(map[*ir.Name]bool)
	for _, call := range p.uses {
		fn := staticTarget(call)
		if fn == nil || len(call.Args) == 0 || !p.check(call.Args[0], fn.Type().Recv().Type) {
			reject(call, "method requires an immutable record from its declaring package")
		}
	}
	for x, ok := range p.proven {
		if ok {
			fact := pkg.OwnershipSummaries[x.Curfn]
			fact.Frozen = true // No unseen callers through export data.
			saveSummary(pkg, x.Curfn, fact)
		}
	}
}

func (p receiverProof) check(arg ir.Node, t *types.Type) bool {
	x, ok := arg.(*ir.Name)
	if !ok || !types.Identical(x.Type(), t) {
		return false
	}
	if staticRecord(x) {
		return x.Sym().Pkg == t.Elem().Sym().Pkg
	}
	fn := x.Curfn
	if x.Class != ir.PPARAM || x.Addrtaken() || fn == nil || ir.Reassigned(x) {
		return false
	}
	// A method with the same entry requirement may borrow its
	// receiver again. Its callers must satisfy the same check.
	if recv := fn.Type().Recv(); recv != nil {
		return recv.Nname == x && typecheck.Target.OwnershipSummaries[fn].StaticReceiver
	}
	if valid, seen := p.proven[x]; seen {
		return valid
	}
	p.proven[x] = false
	if !concreteBody(fn) || types.IsExported(fn.Sym().Name) || fn.Sym().Linkname != "" || handoffWorker(fn) {
		return false
	}
	for i, f := range fn.Type().Params() {
		if f.Nname != x {
			continue
		}
		// Interface dispatch may have removed the last reference
		// to a private specialization. Only direct calls can enter
		// the remaining functions, and none may be exported.
		for _, call := range p.calls[fn] {
			if call == nil || i >= len(call.Args) || !p.check(call.Args[i], t) {
				return false
			}
		}
		p.proven[x] = true
		return true
	}
	return false
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func waitGroupType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync" && t.Sym().Name == "WaitGroup"
}

func onceType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync" && t.Sym().Name == "Once"
}

// WaitGroup and Once methods are compiler operations in the checked sync
// package. Retain their ordinary signatures and verify each use against
// the declaration exported with the checked archive.
func syncOperation(fn *ir.Func) string {
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || !r.Type.IsPtr() || sig.HasShape() || sig.IsVariadic() ||
		sig.NumResults() != 0 || fn.Wrapper() || fn.ABIWrapper() {
		return ""
	}
	t := r.Type.Elem()
	if !waitGroupType(t) && !onceType(t) {
		return ""
	}
	_, name := types.SplitMethSuffix(fn.Sym().Name)
	if onceType(t) != (name == ".Do") {
		return ""
	}
	switch name {
	case ".Wait", ".Done":
		if sig.NumParams() == 0 {
			return name
		}
	case ".Add":
		if sig.NumParams() == 1 && sig.Param(0).Type == types.Types[types.TINT] {
			return name
		}
	case ".Go", ".Do":
		if sig.NumParams() == 1 && types.Identical(sig.Param(0).Type, types.NewSignature(nil, nil, nil)) {
			return name
		}
	}
	return ""
}

func syncLayout(t *types.Type) bool {
	if t.NumFields() != 2 {
		return false
	}
	if onceType(t) {
		lock := t.Field(1).Type
		return t.Field(0).Type == types.Types[types.TUINT32] && mutexType(lock) && lock.Sym().Name == "Mutex"
	}
	return waitGroupType(t) && t.Field(0).Type == types.Types[types.TUINT64] && t.Field(1).Type == types.Types[types.TUINT32]
}

func checkSyncOperation(pkg *ir.Package, fn *ir.Func) {
	t := fn.Type().Recv().Type.Elem()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || fn.Pragma != 0 || fn.Body != nil || !syncLayout(t) {
		reject(fn, "invalid "+t.Sym().Name+" operation")
		return
	}
	fact := pkg.OwnershipSummaries[fn]
	fact.ReadOnly = []byte{0}
	saveSummary(pkg, fn, fact)
}

func waitCall(n ir.Node) (*ir.Name, string) {
	return syncOperationCall(n, waitGroupType)
}

// syncOperationCall accepts only a direct method on a named cell. A
// wrapper, promoted receiver or missing export proof cannot supply it.
func syncOperationCall(n ir.Node, matches func(*types.Type) bool) (*ir.Name, string) {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.IsDDD ||
		call.DeferAt != nil || call.RType != nil || len(call.Init()) != 0 || len(call.KeepAlive) != 0 {
		return nil, ""
	}
	x, sel := directSyncCall(call)
	if x == nil || !matches(x.Type()) {
		return nil, ""
	}
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil {
		return nil, ""
	}
	op := syncOperation(name.Func)
	if op == "" || !types.Identical(sel.X.Type(), name.Func.Type().Recv().Type) ||
		!types.Identical(call.Args[0].Type(), sel.X.Type()) || len(call.Args) != 1+name.Func.Type().NumParams() {
		return nil, ""
	}
	// The declaration mutates the receiver and covers both fields.
	fact, ok := typecheck.Target.OwnershipSummaries[name.Func]
	if !ok || !bytes.Equal(fact.ReadOnly, []byte{0}) || !bytes.Equal(fact.ReceiverFields, []byte{3}) {
		return nil, ""
	}
	return x, op
}

func syncDecl(fn *ir.Func, n ir.Node, matches func(*types.Type) bool) *ir.Name {
	as, ok := n.(*ir.AssignStmt)
	if !ok || len(as.Init()) != 1 {
		return nil
	}
	x, ok := as.X.(*ir.Name)
	if !ok || !matches(x.Type()) || x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.AutoTemp() {
		return nil
	}
	d, ok := as.Init()[0].(*ir.Decl)
	if !ok || d.X != x || d.Op() != ir.ODCL {
		return nil
	}
	if as.Y != nil {
		lit, ok := as.Y.(*ir.CompLitExpr)
		if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.List) != 0 || len(lit.Init()) != 0 {
			return nil
		}
	}
	return x
}

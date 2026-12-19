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

// WaitGroup methods are compiler operations in the checked sync
// package. Retain their ordinary signatures and verify each use against
// the declaration exported with the checked archive.
func waitMethod(fn *ir.Func) string {
	sig := fn.Type()
	r := sig.Recv()
	if r == nil || !r.Type.IsPtr() || !waitGroupType(r.Type.Elem()) || sig.HasShape() || sig.IsVariadic() ||
		sig.NumResults() != 0 || fn.Wrapper() || fn.ABIWrapper() {
		return ""
	}
	_, name := types.SplitMethSuffix(fn.Sym().Name)
	switch name {
	case ".Wait", ".Done":
		if sig.NumParams() == 0 {
			return name
		}
	case ".Add":
		if sig.NumParams() == 1 && sig.Param(0).Type == types.Types[types.TINT] {
			return name
		}
	case ".Go":
		if sig.NumParams() == 1 && types.Identical(sig.Param(0).Type, types.NewSignature(nil, nil, nil)) {
			return name
		}
	}
	return ""
}

func checkWaitMethod(pkg *ir.Package, fn *ir.Func) {
	t := fn.Type().Recv().Type.Elem()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || fn.Pragma != 0 || fn.Body != nil ||
		t.NumFields() != 2 || t.Field(0).Type != types.Types[types.TUINT64] || t.Field(1).Type != types.Types[types.TUINT32] {
		reject(fn, "invalid WaitGroup operation")
		return
	}
	fact := pkg.OwnershipSummaries[fn]
	fact.ReadOnly = []byte{0}
	saveSummary(pkg, fn, fact)
}

// waitCall accepts only a direct method on an addressable group. A
// wrapper, promoted receiver or missing export proof cannot supply it.
func waitCall(n ir.Node) (*ir.Name, string) {
	call, ok := n.(*ir.CallExpr)
	if !ok || call.IsDDD ||
		call.DeferAt != nil || call.RType != nil || len(call.Init()) != 0 || len(call.KeepAlive) != 0 {
		return nil, ""
	}
	x, sel := directSyncCall(call)
	if x == nil || !waitGroupType(x.Type()) {
		return nil, ""
	}
	name := ir.MethodExprName(sel)
	if name == nil || name.Func == nil {
		return nil, ""
	}
	op := waitMethod(name.Func)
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

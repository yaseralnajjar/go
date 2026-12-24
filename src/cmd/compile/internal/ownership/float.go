// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// FloatOperation reports whether the compiler supplies this math declaration.
func FloatOperation(name string) bool {
	in, _ := floatSignature(name)
	return in != types.Txxx
}

func floatSignature(name string) (in, out types.Kind) {
	switch name {
	case "Float32bits":
		return types.TFLOAT32, types.TUINT32
	case "Float64bits":
		return types.TFLOAT64, types.TUINT64
	case "Float32frombits":
		return types.TUINT32, types.TFLOAT32
	case "Float64frombits":
		return types.TUINT64, types.TFLOAT64
	}
	return types.Txxx, types.Txxx
}

// Install real Go bodies so taking a function value cannot bypass the
// signature check or require an addressable assembly implementation.
func installFloatOperation(fn *ir.Func) {
	in, out := floatSignature(fn.Sym().Name)
	sig := fn.Type()
	if !base.Flag.Std || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" || fn.Pragma != ir.Noescape ||
		len(fn.Body) != 0 || sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || in == types.Txxx ||
		sig.NumParams() != 1 || sig.NumResults() != 1 || sig.Param(0).Type != types.Types[in] || sig.Result(0).Type != types.Types[out] {
		reject(fn, "invalid floating-point bit conversion")
		return
	}
	x, ok := sig.Param(0).Nname.(*ir.Name)
	if !ok || x == nil || x.Curfn != fn || sig.Param(0).Sym == nil || sig.Param(0).Sym.IsBlank() {
		reject(fn, "expected a named floating-point conversion parameter")
		return
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		value := UnpackScalar(PackScalar(x), types.Types[out])
		fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), ir.Nodes{value}))}
	})
}

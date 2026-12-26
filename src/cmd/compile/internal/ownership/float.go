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
	installFloatBits(fn, x, types.Types[out])
}

func installFloatBits(fn *ir.Func, x *ir.Name, out *types.Type) {
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		value := UnpackScalar(PackScalar(x), out)
		fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(fn.Pos(), ir.Nodes{value}))}
	})
}

// installScalarBits removes the two pointer conversions and the load in
// return *(*T)(unsafe.Pointer(&x)). The parameter is evaluated by the
// caller. Its address cannot appear elsewhere in this body.
func installScalarBits(fn *ir.Func) bool {
	sig := fn.Type()
	if len(fn.Body) != 1 || fn.Pragma&^ir.Noinline != 0 || fn.Sym().Linkname != "" || sig.Recv() != nil || sig.NumParams() != 1 || sig.NumResults() != 1 || sig.HasShape() || sig.IsVariadic() {
		return false
	}
	load, ok := singleReturn(fn.Body[0]).(*ir.StarExpr)
	if !ok || load.Op() != ir.ODEREF || load.Type() != sig.Result(0).Type {
		return false
	}
	cast, ok := load.X.(*ir.ConvExpr)
	if !ok || cast.Op() != ir.OCONVNOP || len(cast.Init()) != 0 || !cast.Type().IsPtr() || cast.Type().Elem() != load.Type() {
		return false
	}
	ptr, ok := cast.X.(*ir.ConvExpr)
	if !ok || ptr.Op() != ir.OCONVNOP || len(ptr.Init()) != 0 || ptr.Type() != types.Types[types.TUNSAFEPTR] {
		return false
	}
	addr, ok := ptr.X.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return false
	}
	x, ok := addr.X.(*ir.Name)
	if !ok || x.Class != ir.PPARAM || x.Curfn != fn || sig.Param(0).Nname != x {
		return false
	}
	in, out := x.Type(), load.Type()
	if !(in == types.Types[types.TFLOAT32] && out == types.Types[types.TUINT32] ||
		in == types.Types[types.TUINT32] && out == types.Types[types.TFLOAT32] ||
		in == types.Types[types.TFLOAT64] && out == types.Types[types.TUINT64] ||
		in == types.Types[types.TUINT64] && out == types.Types[types.TFLOAT64]) {
		return false
	}
	x.SetAddrtaken(false)
	installFloatBits(fn, x, out)
	return true
}

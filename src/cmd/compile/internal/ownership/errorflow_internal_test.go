// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Check the work queue against an independent search from each root.
// A path ending at an unknown callee or revisiting any active function
// prevents a static result proof, even if another path returns nil.
func FuzzErrorFlow(f *testing.F) {
	initReleaseTestTypes()
	oldTarget, oldPkg := typecheck.Target, types.LocalPkg
	defer func() { typecheck.Target, types.LocalPkg = oldTarget, oldPkg }()
	types.LocalPkg = types.NewPkg("error.flow", "flow")
	leaf := types.NewPkg("error.flow.leaf", "leaf")
	pos := src.NoXPos
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, types.ErrorType)})
	trusted := ir.NewFunc(pos, pos, leaf.Lookup("Known"), sig)
	unknown := ir.NewFunc(pos, pos, leaf.Lookup("Unknown"), sig)
	f.Add([]byte{1, 1, 2, 3, 3, 3})
	f.Add([]byte{1, 2, 2, 2, 3, 4})
	f.Add([]byte{1, 2, 0, 3, 4, 5})
	f.Add([]byte{0, 0})
	f.Add([]byte{129, 1, 2, 3, 131, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/2, 12)
		if n == 0 {
			return
		}
		pkg := &ir.Package{OwnershipSummaries: map[*ir.Func]ir.OwnershipSummary{trusted: {ErrorResult: true}}}
		typecheck.Target = pkg
		for i := range n {
			// Mix explicit returns and successive assignments before
			// a bare return. Neither write may bypass the proof.
			signature := sig
			if data[2*i]&128 != 0 {
				field := types.NewField(pos, types.LocalPkg.Lookup("err"), types.ErrorType)
				out := ir.NewNameAt(pos, field.Sym, field.Type)
				out.Class = ir.PPARAMOUT
				field.Nname = out
				signature = types.NewSignature(nil, nil, []*types.Field{field})
			}
			fn := ir.NewFunc(pos, pos, types.LocalPkg.LookupNum("f", i), signature)
			pkg.Funcs = append(pkg.Funcs, fn)
		}
		sources := append([]*ir.Func(nil), pkg.Funcs...)
		sources = append(sources, nil, trusted, unknown)
		for i, fn := range pkg.Funcs {
			for _, v := range data[2*i : 2*i+2] {
				var result ir.Node = ir.NewNilExpr(pos, types.ErrorType)
				if target := sources[int(v)%len(sources)]; target != nil {
					call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil)
					call.SetType(types.ErrorType)
					result = call
				}
				if out := errorOutput(fn); out != nil {
					fn.Body.Append(ir.NewAssignStmt(pos, out, result))
				} else {
					fn.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{result}))
				}
			}
			if errorOutput(fn) != nil {
				fn.Body.Append(ir.NewReturnStmt(pos, nil))
			}
		}
		got := errorFunctions(pkg)
		var valid func(int, uint16) bool
		valid = func(i int, path uint16) bool {
			if i >= n {
				return i <= n+1
			}
			if path&(1<<i) != 0 {
				return false
			}
			path |= 1 << i
			for _, v := range data[2*i : 2*i+2] {
				if !valid(int(v)%(n+3), path) {
					return false
				}
			}
			return true
		}
		for i, fn := range pkg.Funcs {
			if got[fn] != valid(i, 0) {
				t.Fatalf("edges=%v function=%d accepted=%v", data[:2*n], i, got[fn])
			}
		}
	})
}

// Corrupt one part of the original multiExpr at a time. A rewrite that
// ignored a conversion or an initializer could lose an observable effect.
func TestErrorTuple(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("error.flow.tuple", "tuple")
	word := types.Types[types.TINT]
	for _, test := range []string{"valid", "definition", "missing declaration", "order", "address", "user variable", "different slot", "other type", "holder", "call initializer", "holder initializer", "conversion", "keep alive", "deferred", "other signature", "missing result"} {
		t.Run(test, func(t *testing.T) {
			fields := []*types.Field{types.NewField(pos, nil, word), types.NewField(pos, nil, types.ErrorType)}
			sig := types.NewSignature(nil, nil, fields)
			fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			call.SetType(sig.ResultsTuple())
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
			inner.Def = true
			for i, f := range fields {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), f.Type)
				x.SetAutoTemp(true)
				x.Class = ir.PAUTO
				x.Defn = inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			a, b := inner.Lhs[0].(*ir.Name), inner.Lhs[1].(*ir.Name)
			holder := ir.InitExpr(ir.Nodes{inner}, a).(*ir.ConvExpr)
			values := ir.Nodes{holder, b}
			if errorTuple(values) != call {
				t.Fatal("valid tuple rejected")
			}
			effect := ir.NewAssignStmt(pos, a, ir.NewInt(pos, 1))
			switch test {
			case "valid":
				return
			case "definition":
				a.Defn = nil
			case "missing declaration":
				inner.SetInit(inner.Init()[:1])
			case "order":
				init := inner.Init()
				init[0], init[1] = init[1], init[0]
			case "address":
				b.SetAddrtaken(true)
			case "user variable":
				b.SetAutoTemp(false)
			case "different slot":
				values[1] = a
			case "other type":
				b.SetType(word)
			case "holder":
				holder.SetType(types.Types[types.TUINT])
			case "call initializer":
				call.SetInit(ir.Nodes{effect})
			case "holder initializer":
				holder.PtrInit().Append(effect)
			case "conversion":
				values[1] = ir.NewConvExpr(pos, ir.OCONVNOP, types.ErrorType, b)
			case "keep alive":
				call.KeepAlive = append(call.KeepAlive, b)
			case "deferred":
				call.GoDefer = true
			case "other signature":
				call.SetType(types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, word), types.NewField(pos, nil, types.ErrorType)}).ResultsTuple())
			case "missing result":
				inner.Lhs = inner.Lhs[:1]
			}
			if errorTuple(values) != nil {
				t.Fatal("accepted altered tuple")
			}
		})
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"testing"
)

// Independently propagate purity from the leaves. A cycle never
// becomes safe, even with an otherwise constant return. Reuse the
// proof across calls with different arguments and query orders.
func FuzzInitializerProof(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	types.LocalPkg = types.NewPkg("initializer.proof", "proof")
	word := types.Types[types.TINT]
	field := func() *types.Field { return types.NewField(pos, nil, word) }
	sig := types.NewSignature(nil, nil, []*types.Field{field()})
	call := func(fn *ir.Func, args ...ir.Node) *ir.CallExpr {
		n := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, args)
		n.SetType(word)
		return n
	}
	wrap := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("wrap"), types.NewSignature(nil, []*types.Field{field()}, []*types.Field{field()}))
	wrap.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{ir.NewInt(pos, 1)})}
	f.Add([]byte{0, 0, 0, 1, 0, 1, 2, 0, 1})
	f.Add([]byte{1, 1, 1, 1, 0, 0, 3, 0, 0})
	f.Add([]byte{0, 0, 0, 1, 0, 0, 2, 0, 1, 2, 1, 2})
	f.Add([]byte{8, 0, 0, 9, 0, 1, 10, 1, 0})
	f.Add([]byte{24, 0, 0, 40, 0, 0, 10, 0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := len(data) / 3
		if n < 1 || n > 32 {
			return
		}
		funcs := make([]*ir.Func, n)
		for i := range funcs {
			funcs[i] = ir.NewFunc(pos, pos, types.LocalPkg.LookupNum("fn", i), sig)
		}
		for i, fn := range funcs {
			a, b := int(data[3*i+1])%n, int(data[3*i+2])%n
			x := call(funcs[a])
			var v ir.Node = x
			switch data[3*i] % 8 {
			case 0:
				v = ir.NewInt(pos, 1)
				v.SetType(word)
			case 1:
			case 2:
				v = ir.NewBinaryExpr(pos, ir.OADD, x, call(funcs[b]))
				v.SetType(word)
			case 3:
				x.SetInit(ir.Nodes{call(funcs[b])})
			case 4:
				x.DeferAt = call(funcs[b])
			case 5:
				x.RType = call(funcs[b])
			case 6:
				x.GoDefer = true
			case 7:
				v = ir.NewBinaryExpr(pos, ir.ODIV, x, call(funcs[b]))
				v.SetType(word)
			}
			if data[3*i]&8 != 0 {
				local := ir.NewNameAt(pos, types.LocalPkg.Lookup("local"), word)
				local.Curfn, local.Class = fn, ir.PAUTO
				as := ir.NewAssignStmt(pos, local, v)
				as.Def, local.Defn = true, as
				as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, local)})
				if data[3*i]&16 != 0 {
					as.SetInit(ir.Nodes{call(funcs[b])})
				}
				if data[3*i]&32 != 0 {
					as.Y = local
				}
				fn.Body.Append(as)
				v = local
			}
			fn.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{v}))
		}
		safe := make([]bool, n)
		for range n {
			for i := range funcs {
				a, b := int(data[3*i+1])%n, int(data[3*i+2])%n
				if data[3*i]&8 != 0 && data[3*i]&(16|32) != 0 {
					continue
				}
				switch data[3*i] % 8 {
				case 0:
					safe[i] = true
				case 1:
					safe[i] = safe[a]
				case 2:
					safe[i] = safe[a] && safe[b]
				}
			}
		}
		scope := initializerScope{proof: make(initializerProof)}
		for j := range funcs {
			i := (j + int(data[0])) % n
			v := call(wrap, call(funcs[i]))
			if inertValue(v, nil) {
				t.Fatal("a call was admitted outside package initialization")
			}
			if got := scope.value(v); got != safe[i] {
				t.Fatalf("%x root %d: got %v, want %v", data, i, got, safe[i])
			}
		}
	})
}

func TestFunctionInitializer(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("initializer.literal", "literal")
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	types.LocalPkg = pkg
	sig := types.NewSignature(nil, nil, nil)
	parent := ir.NewFunc(pos, pos, pkg.Lookup("parent"), sig)
	value := ir.NewNameAt(pos, pkg.Lookup("value"), types.Types[types.TINT])
	for i, kind := range []string{"plain", "capture", "wrapper", "storage", "init", "detached"} {
		t.Run(kind, func(t *testing.T) {
			fn := ir.NewClosureFunc(pos, pos, ir.OCLOSURE, sig, parent, ir.NewPackage(true), i+1)
			lit := fn.OClosure
			switch kind {
			case "capture":
				fn.ClosureVars = []*ir.Name{value}
			case "wrapper":
				lit.IsGoWrap = true
			case "storage":
				lit.Prealloc = value
			case "init":
				lit.SetInit(ir.Nodes{ir.NewAssignStmt(pos, value, ir.NewInt(pos, 1))})
			case "detached":
				fn.OClosure = nil
			}
			if inertValue(lit, nil) {
				t.Fatal("function literal admitted outside initializer proof")
			}
			if got := (initializerScope{proof: make(initializerProof)}).value(lit); got != (kind == "plain") {
				t.Fatalf("initializer can be omitted = %t", got)
			}
		})
	}
}

func TestStaticFunctionImportProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	leaf := types.NewPkg("initializer.static", "leaf")
	other := types.NewPkg("initializer.other", "other")
	sig := types.NewSignature(nil, nil, nil)
	for _, kind := range []string{"checked", "missing proof", "other package", "private variable", "wrong signature", "nonfunction", "local", "missing target", "wrapper", "detached"} {
		t.Run(kind, func(t *testing.T) {
			pkg := ir.NewPackage(true)
			x := ir.NewNameAt(pos, leaf.Lookup("Apply"), sig)
			fn := ir.NewFunc(pos, pos, leaf.Lookup("apply"), sig)
			x.Class = ir.PEXTERN
			target := fn.Nname
			switch kind {
			case "other package":
				x = ir.NewNameAt(pos, other.Lookup("Apply"), sig)
				x.Class = ir.PEXTERN
			case "private variable":
				x = ir.NewNameAt(pos, leaf.Lookup("alias"), sig)
				x.Class = ir.PEXTERN
			case "wrong signature":
				x.SetType(types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, types.Types[types.TINT])}))
			case "nonfunction":
				target.SetType(types.Types[types.TINT])
			case "local":
				x.Class = ir.PAUTO
			case "missing target":
				target = nil
			case "wrapper":
				fn.SetWrapper(true)
			case "detached":
				fn.Nname = nil
			}
			if kind != "missing proof" {
				saveSummary(pkg, fn, ir.OwnershipSummary{})
			}
			want := kind == "checked"
			if ImportStaticFunction(pkg, x, target) != want || (len(pkg.OwnershipStaticFuncs) != 0) != want || want && pkg.OwnershipStaticFuncs[x] != target {
				t.Fatalf("unexpected static binding for %s", kind)
			}
		})
	}
}

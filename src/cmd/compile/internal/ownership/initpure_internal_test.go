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
			fn.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{v})}
		}
		safe := make([]bool, n)
		for range n {
			for i := range funcs {
				a, b := int(data[3*i+1])%n, int(data[3*i+2])%n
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
		proof := make(initializerProof)
		for j := range funcs {
			i := (j + int(data[0])) % n
			v := call(wrap, call(funcs[i]))
			if inertValue(v, nil) {
				t.Fatal("a call was admitted outside package initialization")
			}
			if got := proof.value(v, nil); got != safe[i] {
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
			fn := ir.NewClosureFunc(pos, pos, ir.OCLOSURE, sig, parent, new(ir.Package), i+1)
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
			if got := make(initializerProof).value(lit, nil); got != (kind == "plain") {
				t.Fatalf("initializer can be omitted = %t", got)
			}
		})
	}
}

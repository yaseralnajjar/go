// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A singleton has one concrete type and no state. Keep the concrete
// type, including its optional methods, across package boundaries.
// Every use must disappear into a checked, statically bound call or
// local binding. In particular, no package may replace the value.
func SaveSingleton(pkg *ir.Package, x *ir.Name, t *types.Type) {
	if pkg.OwnershipSingletons == nil {
		pkg.OwnershipSingletons = make(map[*ir.Name]*types.Type)
	}
	pkg.OwnershipSingletons[x] = t
}

// CollectSingletons runs before template selection. Only erase a prefix of
// direct, effect-free initializers. A call in an earlier initializer could
// otherwise observe the zero interface through dynamic dispatch.
func CollectSingletons(pkg *ir.Package) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for len(fn.Body) > 0 {
			as, ok := fn.Body[0].(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || as.Y == nil {
				break
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Class != ir.PEXTERN || x.Defn != as || x.Sym().Pkg != types.LocalPkg ||
				!interfaceParameterType(x.Type()) {
				break
			}
			// pkgInit inserts this implicit assignment conversion
			// after reading the literal. It carries no runtime operands.
			conv, ok := as.Y.(*ir.ConvExpr)
			if !ok || conv.Op() != ir.OCONVIFACE || !conv.Implicit() || conv.Type() != x.Type() ||
				len(conv.Init()) != 0 || conv.TypeWord != nil || conv.SrcRType != nil ||
				conv.ElemRType != nil || conv.ElemElemRType != nil {
				break
			}
			lit, ok := conv.X.(*ir.CompLitExpr)
			if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || len(lit.List) != 0 ||
				!EmptyStruct(lit.Type()) || lit.Type().Sym() == nil || lit.Type().Sym().Pkg != types.LocalPkg {
				break
			}
			SaveSingleton(pkg, x, lit.Type())
			fn.Body = fn.Body[1:]
		}
	}
	if len(pkg.OwnershipSingletons) != 0 {
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool {
			return pkg.OwnershipSingletons[x] != nil && x.Sym().Pkg == types.LocalPkg
		})
	}
}

// Validate imported facts after reading all types and method sets.
func validateSingletons(pkg *ir.Package) {
	for x, t := range pkg.OwnershipSingletons {
		if x.Class != ir.PEXTERN || x.Sym().Linkname != "" || x.Embed != nil || ir.IsBlank(x) ||
			x.Addrtaken() || !interfaceParameterType(x.Type()) || !EmptyStruct(t) ||
			t.Sym() == nil || t.Sym().Pkg != x.Sym().Pkg || t.HasShape() || t.IsFullyInstantiated() ||
			!typecheck.Implements(t, x.Type()) {
			reject(x, "invalid stateless interface binding")
		}
	}
}

func singletonValue(n ir.Node) ir.Node {
	x, ok := n.(*ir.Name)
	if !ok || x.Class != ir.PEXTERN {
		return nil
	}
	t := typecheck.Target.OwnershipSingletons[x]
	if t == nil {
		return nil
	}
	v := ir.NewCompLitExpr(x.Pos(), ir.OSTRUCTLIT, t, nil)
	v.SetTypecheck(1)
	return v
}

// A helper can bring a private receiver into the executable through
// an indirect dependency. Only admit the exact named type with its
// declaring package's checked method summary. The ordinary call checker
// enforces that summary, including the argument and result conventions.
func singletonMethod(fn *ir.Func) bool {
	pkg := typecheck.Target
	t := fn.Type().Recv().Type
	if _, ok := pkg.OwnershipSummaries[fn]; !ok || !EmptyStruct(t) || t.Sym() == nil ||
		t.Sym().Pkg != fn.Sym().Pkg || t.Sym().Pkg == types.LocalPkg {
		return false
	}
	for _, recv := range pkg.OwnershipSingletons {
		if t == recv {
			return true
		}
	}
	return false
}

// After argument and local specialization, only immediate method calls
// may remain. Check the hidden operands as well as source expressions.
func lowerSingletonCalls(pkg *ir.Package) {
	if len(pkg.OwnershipSingletons) == 0 {
		return
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.Name:
			if pkg.OwnershipSingletons[n] != nil {
				reject(n, "stateless interface must be immutable and used only for checked calls")
				return true
			}
		case *ir.CallExpr:
			if n.Op() == ir.OCALLINTER && !n.GoDefer && n.DeferAt == nil && len(n.KeepAlive) == 0 {
				sel := n.Fun.(*ir.SelectorExpr)
				if v := singletonValue(sel.X); v != nil && len(sel.Init()) == 0 && sel.Selection != nil {
					n.SetOp(ir.OCALLFUNC)
					n.Fun = typecheck.NewMethodExpr(sel.Pos(), v.Type(), sel.Selection.Sym)
					n.Args = append(ir.Nodes{v}, n.Args...)
				}
			}
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		if visit(fn) {
			return
		}
	}
}

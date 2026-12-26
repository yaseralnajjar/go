// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A private map with constant contents and only point reads has no
// observable storage identity. Compile it as a balanced search over
// constants. Keep the key as a function argument so even a miss or a
// lookup in an empty table evaluates it exactly once.
type constantMap struct {
	entries             []*ir.KeyExpr
	needValue, needPair bool
	value, pair         *ir.Func
}

func constantMapLiteral(as *ir.AssignStmt) *constantMap {
	lit, ok := as.Y.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OMAPLIT || len(lit.Init()) != 0 || lit.Prealloc != nil || lit.Len != 0 || !mapDescriptor(lit.RType) {
		return nil
	}
	key, elem := lit.Type().Key(), lit.Type().Elem()
	if !key.IsInteger() && !key.IsString() || !wordScalar(elem) && !elem.IsString() {
		return nil
	}
	m := new(constantMap)
	for _, n := range lit.List {
		kv, ok := n.(*ir.KeyExpr)
		if !ok || len(kv.Init()) != 0 || !mapConstant(kv.Key, key) || !mapConstant(kv.Value, elem) {
			return nil
		}
		m.entries = append(m.entries, kv)
	}
	slices.SortFunc(m.entries, func(a, b *ir.KeyExpr) int {
		if constant.Compare(a.Key.Val(), token.LSS, b.Key.Val()) {
			return -1
		}
		if constant.Compare(a.Key.Val(), token.GTR, b.Key.Val()) {
			return 1
		}
		return 0
	})
	for i := 1; i < len(m.entries); i++ {
		if constant.Compare(m.entries[i-1].Key.Val(), token.EQL, m.entries[i].Key.Val()) {
			return nil
		}
	}
	return m
}

// Only a static type address may disappear with the map. Dictionary
// reads and operands with initializers require their own proof.
func mapDescriptor(n ir.Node) bool {
	return n == nil || n.Op() == ir.OADDR && inertValue(n, nil)
}

func mapConstant(n ir.Node, t *types.Type) bool {
	return n != nil && n.Op() == ir.OLITERAL && len(n.Init()) == 0 && types.Identical(n.Type(), t)
}

func lowerConstantMaps(pkg *ir.Package) {
	init, maps := constantMapInitializers(pkg)
	if len(maps) == 0 {
		return
	}
	checkConstantMapUses(pkg, maps)
	if len(maps) != 0 {
		rewriteConstantMaps(pkg, init, maps)
	}
}

func constantMapInitializers(pkg *ir.Package) (*ir.Func, map[*ir.Name]*constantMap) {
	maps := make(map[*ir.Name]*constantMap)
	var init *ir.Func
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		if init != nil {
			return nil, nil
		}
		init = fn
		// A preceding initializer might call back into the package and
		// observe an empty map. Stop before any such call.
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || as.Y == nil {
				break
			}
			name, ok := as.X.(*ir.Name)
			if !ok || !packageStorage(name) || name.Sym().Pkg != types.LocalPkg || name.Defn != as {
				break
			}
			if name.Type().IsMap() && !types.IsExported(name.Sym().Name) && name.Embed == nil && !ir.IsBlank(name) {
				if m := constantMapLiteral(as); m != nil {
					maps[name] = m
					continue
				}
			}
			if !inertValue(as.Y, nil) {
				break
			}
		}
	}
	return init, maps
}

func checkConstantMapUses(pkg *ir.Package, maps map[*ir.Name]*constantMap) {
	// Check the entire use set, including implicit operands. Any write,
	// address, escape, range or unrecognized operation keeps the map on
	// the normal package storage path.
	var walk nodeWalk
	walk.visit = func(n ir.Node) bool {
		if x, ok := n.(*ir.Name); ok && maps[x] != nil && walk.parent != x.Defn {
			switch v := walk.parent.(type) {
			case *ir.IndexExpr:
				if v.Op() == ir.OINDEXMAP && !v.Assigned && v.X == x && len(v.Init()) == 0 && mapDescriptor(v.RType) {
					if walk.grand != nil && walk.grand.Op() == ir.OAS2MAPR {
						maps[x].needPair = true
					} else {
						maps[x].needValue = true
					}
					return false
				}
			case *ir.UnaryExpr:
				if v.Op() == ir.OLEN && len(v.Init()) == 0 {
					return false
				}
			}
			delete(maps, x)
		}
		return walk.children(n)
	}
	for _, fn := range pkg.Funcs {
		walk.visit(fn)
	}
}

func rewriteConstantMaps(pkg *ir.Package, init *ir.Func, maps map[*ir.Name]*constantMap) {
	// Generate in source order so the object is reproducible.
	init.Body = slices.DeleteFunc(init.Body, func(n ir.Node) bool {
		as, ok := n.(*ir.AssignStmt)
		if !ok {
			return false
		}
		x, _ := as.X.(*ir.Name)
		m := maps[x]
		if m == nil || x.Defn != as {
			return false
		}
		if m.needValue {
			m.value = m.lookup(x, false, len(pkg.Funcs))
		}
		if m.needPair {
			m.pair = m.lookup(x, true, len(pkg.Funcs))
		}
		return true
	})
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return maps[x] != nil })
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if as, ok := n.(*ir.AssignListStmt); ok && as.Op() == ir.OAS2MAPR {
			idx := as.Rhs[0].(*ir.IndexExpr)
			x, _ := idx.X.(*ir.Name)
			if m := maps[x]; m != nil {
				as.SetOp(ir.OAS2FUNC)
				as.Rhs[0] = typecheck.Call(idx.Pos(), m.pair.Nname, ir.Nodes{idx.Index}, false)
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		switch v := n.(type) {
		case *ir.IndexExpr:
			x, _ := v.X.(*ir.Name)
			if m := maps[x]; m != nil {
				return typecheck.Call(v.Pos(), m.value.Nname, ir.Nodes{v.Index}, false)
			}
		case *ir.UnaryExpr:
			x, _ := v.X.(*ir.Name)
			if m := maps[x]; m != nil {
				return ir.NewBasicLit(v.Pos(), v.Type(), constant.MakeInt64(int64(len(m.entries))))
			}
		}
		return n
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			for i, n := range fn.Body {
				fn.Body[i] = edit(n)
			}
		})
	}
}

func (m *constantMap) lookup(x *ir.Name, pair bool, id int) *ir.Func {
	pos := x.Pos()
	arg := types.NewField(pos, typecheck.Lookup("key"), x.Type().Key())
	results := []*types.Field{types.NewField(pos, nil, x.Type().Elem())}
	if pair {
		results = append(results, types.NewField(pos, nil, types.Types[types.TBOOL]))
	}
	sig := types.NewSignature(nil, []*types.Field{arg}, results)
	fn := ir.NewFunc(pos, pos, typecheck.LookupNum(".ownershipLookup.", id), sig)
	typecheck.DeclFunc(fn)
	defer typecheck.FinishFuncBody()
	fn.Pragma = ir.Noinline
	key := fn.Dcl[0]
	ret := func(value ir.Node, ok bool) ir.Node {
		values := ir.Nodes{value}
		if pair {
			values.Append(ir.NewBool(pos, ok))
		}
		return typecheck.Stmt(ir.NewReturnStmt(pos, values))
	}
	var search func([]*ir.KeyExpr) ir.Node
	search = func(entries []*ir.KeyExpr) ir.Node {
		if len(entries) == 1 {
			kv := entries[0]
			test := ir.NewBinaryExpr(pos, ir.OEQ, key, kv.Key)
			return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{ret(kv.Value, true)}, nil))
		}
		mid := len(entries) / 2
		test := ir.NewBinaryExpr(pos, ir.OLT, key, entries[mid].Key)
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{search(entries[:mid])}, ir.Nodes{search(entries[mid:])}))
	}
	if len(m.entries) > 0 {
		fn.Body.Append(search(m.entries))
	}
	fn.Body.Append(ret(ir.NewZero(pos, x.Type().Elem()), false))
	return fn
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"
	"slices"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func syncMapType(t *types.Type) bool {
	return t != nil && t.IsStruct() && t.Sym() != nil && t.Sym().Pkg.Path == "sync" && t.Sym().Name == "Map"
}

// Check the intrinsic declaration again at the importing call site.
func mapMethod(fn *ir.Func) string {
	if fn == nil || fn.Sym().Pkg.Path != "sync" || fn.Sym().Linkname != "" || fn.Wrapper() || fn.ABIWrapper() || len(fn.Body) != 0 {
		return ""
	}
	sig := fn.Type()
	recv := sig.Recv()
	if recv == nil || !recv.Type.IsPtr() || sig.HasShape() || sig.IsVariadic() {
		return ""
	}
	t := recv.Type.Elem()
	if !syncMapType(t) || t.NumFields() != 2 || !mutexType(t.Field(1).Type) {
		return ""
	}
	tag := t.Field(0).Type
	if !tag.IsArray() || tag.NumElem() != 0 || tag.Elem().Kind() != types.TFUNC {
		return ""
	}
	for _, arg := range sig.Params() {
		if !arg.Type.IsEmptyInterface() {
			return ""
		}
	}
	_, name := types.SplitMethSuffix(fn.Sym().Name)
	var args, results int
	switch name {
	case ".Clear":
	case ".Delete":
		args = 1
	case ".Store":
		args = 2
	case ".Load", ".LoadAndDelete":
		args, results = 1, 2
	case ".Swap", ".LoadOrStore":
		args, results = 2, 2
	case ".CompareAndDelete":
		args, results = 2, 1
	case ".CompareAndSwap":
		args, results = 3, 1
	default:
		return ""
	}
	if sig.NumParams() != args || sig.NumResults() != results ||
		results > 0 && sig.Result(results-1).Type != types.Types[types.TBOOL] ||
		results == 2 && !sig.Result(0).Type.IsEmptyInterface() {
		return ""
	}
	return strings.TrimPrefix(name, ".")
}

// The complete set of map accesses determines the representation. A key
// includes its dynamic type, so int(1), uint(1), and a named integer with
// the same value designate different cells. Keep discovery order for codegen.
type mapStorage struct {
	keys       []ir.Node
	entries    []*valueCell
	clear      *ir.Func
	needsClear bool
}

func (m *mapStorage) entry(arg ir.Node) *valueCell {
	box, ok := arg.(*ir.ConvExpr)
	if !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 {
		return nil
	}
	key := box.X
	if x, ok := key.(*ir.Name); ok && x.Class == ir.PAUTO && !x.Addrtaken() && !ir.Reassigned(x) {
		key = ir.StaticValue(x)
	}
	t := key.Type()
	if key.Op() != ir.OLITERAL || len(key.Init()) != 0 || !types.IdenticalStrict(t, box.X.Type()) ||
		!(t.IsInteger() || t.IsBoolean() || t.IsString()) {
		return nil
	}
	for i, k := range m.keys {
		if types.IdenticalStrict(t, k.Type()) && constant.Compare(k.Val(), token.EQL, key.Val()) {
			return m.entries[i]
		}
	}
	c := &valueCell{}
	m.keys = append(m.keys, key)
	m.entries = append(m.entries, c)
	return c
}

type mapPlan struct {
	valuePlan
	maps      map[*ir.Name]*mapStorage
	clear     map[*ir.CallExpr]*mapStorage
	inputs    ir.NameSet
	publish   map[*ir.CallExpr]*ir.Name
	bindings  map[*ir.AssignListStmt]*ir.CallExpr
	status    map[*ir.Name]*ir.Name
	always    ir.NameSet
	permitted map[*ir.TypeAssertExpr]bool
}

func (p *mapPlan) record(call *ir.CallExpr) {
	x, op := snapshotCall(call, syncMapType, mapMethod)
	if x == nil {
		return
	}
	m := p.maps[x]
	if m == nil {
		m = new(mapStorage)
		p.maps[x] = m
		p.order = append(p.order, x)
	}
	if op == "Clear" {
		p.clear[call] = m
		m.needsClear = true
		return
	}
	c := m.entry(call.Args[1])
	if c == nil {
		reject(call.Args[1], "sync.Map requires a known, comparable key and dynamic type")
		return
	}
	a := valueAccess{cell: c, op: op}
	c.insertIfAbsent = c.insertIfAbsent || op == "LoadOrStore"
	c.usesCAS = c.usesCAS || op == "CompareAndSwap" || op == "CompareAndDelete"
	for _, arg := range call.Args[2:] {
		box, ok := arg.(*ir.ConvExpr)
		if !ok || box.Op() != ir.OCONVIFACE || len(box.Init()) != 0 || box.X.Type().HasShape() {
			reject(arg, "sync.Map requires a concrete non-nil value")
			return
		}
		v := box.X
		t := v.Type()
		if c.payload != nil && !types.IdenticalStrict(t, c.payload) {
			reject(arg, "sync.Map requires one concrete value type per key")
			return
		}
		c.payload = t
		switch {
		case packageField(t):
		case t.IsString():
			if c.text == nil {
				c.text = newSnapshotText(t)
			}
			v = c.text.encode(v)
			if v == nil {
				reject(arg, "sync.Map requires a string with a proven static lifetime")
				return
			}
		case t.IsPtr() && t.Sym() == nil && packageField(t.Elem()) && !c.usesCAS:
			c.indirect = true
			if x, ok := v.(*ir.Name); ok {
				def, ok := x.Defn.(*ir.AssignStmt)
				if !ok || x.Class != ir.PAUTO || !sourceName(ir.CurFunc, x) || !def.Def || def.X != x ||
					!recordDecl(def, x) || x.Addrtaken() || ir.Reassigned(x) || localCell(ir.CurFunc, x, def.Y) == nil {
					reject(x, "sync.Map publication requires a fresh local allocation")
					return
				}
				p.inputs.Add(x)
				p.publish[call] = x
				v = typecheck.Expr(ir.NewStarExpr(v.Pos(), x))
			} else if lit := literalInitializer(v); lit != nil {
				v = lit
			} else {
				reject(arg, "sync.Map requires a fresh immutable pointee")
				return
			}
		default:
			reject(arg, "sync.Map requires a copyable value without observable pointer identity")
			return
		}
		a.args = append(a.args, v)
	}
	// A deletion writes the empty generation, including its zero payload.
	switch op {
	case "Delete":
		a.op = "Store"
	case "LoadAndDelete":
		a.op = "Swap"
	case "CompareAndDelete":
		a.op = "CompareAndSwap"
	}
	if op != a.op {
		a.args = append(a.args, nil)
	}
	p.calls[call] = a
}

func (m *mapStorage) declare(pkg *ir.Package, x *ir.Name) {
	var guard *ir.Name
	for _, c := range m.entries {
		if c.payload == nil {
			// With no publisher the presence bit stays false.
			c.payload = types.Types[types.TBOOL]
		}
		c.guard = guard
		c.declare(pkg, x, "keyed.")
		if base.Errors() != 0 {
			return
		}
		guard = c.guard
	}
	if !m.needsClear || guard == nil {
		return
	}
	// Clear is a single transition even when the entries have different
	// types. Individual calls to Store would expose partially cleared maps.
	pos := x.Pos()
	fn := ir.NewFunc(pos, pos, typecheck.LookupNum("keyed.clear", len(pkg.Externs)), types.NewSignature(nil, nil, nil))
	typecheck.DeclFunc(fn)
	defer typecheck.FinishFuncBody()
	fn.Body.Append(publicationLock(guard, "Lock"))
	for _, c := range m.entries {
		fn.Body.Append(typecheck.Stmt(ir.NewAssignStmt(pos, c.value, ir.NewZero(pos, c.layout))))
	}
	fn.Body.Append(publicationLock(guard, "Unlock"))
	m.clear = fn
}

func lowerSyncMaps(pkg *ir.Package) {
	p := mapPlan{
		maps:      make(map[*ir.Name]*mapStorage),
		clear:     make(map[*ir.CallExpr]*mapStorage),
		publish:   make(map[*ir.CallExpr]*ir.Name),
		bindings:  make(map[*ir.AssignListStmt]*ir.CallExpr),
		status:    make(map[*ir.Name]*ir.Name),
		permitted: make(map[*ir.TypeAssertExpr]bool),
	}
	p.calls = make(map[*ir.CallExpr]valueAccess)
	p.saved = make(map[*ir.Name]*valueCell)
	original := pkg.Funcs
	var main *ir.Func
	for _, fn := range original {
		if frameMain(fn) {
			main = fn
		}
		ir.WithFunc(fn, func() {
			ir.Visit(fn, func(n ir.Node) {
				if call, ok := n.(*ir.CallExpr); ok {
					p.record(call)
				}
			})
		})
	}
	if len(p.maps) == 0 || base.Errors() != 0 {
		return
	}
	var locals ir.NameSet
	if main != nil {
		if !entryFrame(main) || functionReferences(pkg)[main] != 0 || ir.Any(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
			reject(main, "sync.Map requires a single entry frame")
			return
		}
		for _, stmt := range main.Body {
			if x := syncDecl(main, stmt, syncMapType); x != nil {
				locals.Add(x)
			}
		}
	}
	for _, x := range p.order {
		global := x.Class == ir.PEXTERN && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) && x.Sym().Linkname == "" && x.Defn == nil
		if !global && !locals.Has(x) {
			reject(x, "sync.Map requires stable storage in main or a private package variable")
			return
		}
	}
	for _, fn := range original {
		p.checkInputs(fn)
		p.results(fn)
		if base.Errors() != 0 {
			return
		}
	}
	for _, x := range p.order {
		p.maps[x].declare(pkg, x)
		if base.Errors() != 0 {
			return
		}
	}
	remove := func(x *ir.Name) bool { return p.maps[x.Canonical()] != nil }
	for _, fn := range original {
		ir.WithFunc(fn, func() {
			for i, stmt := range fn.Body {
				fn.Body[i] = p.rewriteMap(fn, stmt)
			}
		})
		if base.Errors() != 0 {
			return
		}
		fn.ClosureVars = slices.DeleteFunc(fn.ClosureVars, remove)
		fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return remove(x) })
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, remove)
}

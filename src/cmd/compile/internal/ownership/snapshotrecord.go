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

// A snapshot contains only the parts of an immutable graph that the
// program observes. Slot zero holds the identity of the root, with
// zero reserved for nil. Each other slot represents one projection,
// followed by a previously interned suffix. For example, constructing
// a node with Prev: head copies head.Count into the new Prev.Count.
// This works even when the declared type is recursive.
type snapshotPath struct {
	field  *types.Field
	suffix int
}

type snapshotInterval struct{ first, last int }

type snapshotRead struct {
	name *ir.Name
	slot int
}

type recordSnapshot struct {
	root        *ir.Name
	fixed       int
	stores      map[*ir.AssignStmt]int
	versions    []map[*types.Field]ir.Node
	names       map[*ir.Name]snapshotInterval
	paths       []snapshotPath
	indices     map[snapshotPath]int
	reads       map[ir.Node]snapshotRead
	comparisons map[*ir.BinaryExpr][2]snapshotRead
}

func (p *recordSnapshot) intern(path snapshotPath) int {
	if i, ok := p.indices[path]; ok {
		return i
	}
	i := len(p.paths)
	p.paths = append(p.paths, path)
	p.indices[path] = i
	return i
}

func (p *recordSnapshot) store(as *ir.AssignStmt) bool {
	addr, ok := as.Y.(*ir.AddrExpr)
	if !ok || as.Op() != ir.OAS || as.Def || len(as.Init()) != 0 || addr.Op() != ir.OPTRLIT || addr.Prealloc != nil || len(addr.Init()) != 0 || !types.Identical(addr.Type(), p.root.Type()) {
		return false
	}
	lit, ok := addr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || lit.Prealloc != nil || lit.RType != nil || len(lit.Init()) != 0 || lit.Type() != p.root.Type().Elem() {
		return false
	}
	values := make(map[*types.Field]ir.Node)
	for _, e := range lit.List {
		k, ok := e.(*ir.StructKeyExpr)
		if !ok || len(k.Init()) != 0 || !slices.Contains(lit.Type().Fields(), k.Field) || values[k.Field] != nil {
			return false
		}
		v := k.Value
		if k.Field.Type.IsPtr() {
			if v != p.root && (v.Op() != ir.ONIL || len(v.Init()) != 0) {
				return false
			}
		} else if !localWord(v) {
			return false
		}
		values[k.Field] = v
		p.intern(snapshotPath{field: k.Field})
	}
	p.stores[as] = len(p.versions)
	p.versions = append(p.versions, values)
	return true
}

// A top-level assignment in main creates one version. Other sites may
// execute many times. A site tag can distinguish nil from non-nil for
// those publications, but cannot witness equality of two allocations.
func (p *recordSnapshot) collect(pkg *ir.Package, main *ir.Func) bool {
	for _, stmt := range main.Body {
		if as, ok := stmt.(*ir.AssignStmt); ok && as.X == p.root && !p.store(as) {
			return false
		}
	}
	p.fixed = len(p.stores)
	for _, fn := range pkg.Funcs {
		if anyWithHidden(fn, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok || as.X != p.root || p.stores[as] != 0 {
				return false
			}
			return !p.store(as)
		}) {
			return false
		}
	}
	return len(p.stores) > 0
}

func (p *recordSnapshot) repeated() bool { return len(p.stores) > p.fixed }

// The interval counts completed unconditional publications. Following
// a link consumes one of them or a concurrent/conditional publication.
// Every candidate along the way must retain that link. Nil at the
// terminal position is itself an observable value.
func (p *recordSnapshot) defined(path int, at snapshotInterval) bool {
	for path != 0 {
		if at.first == 0 {
			return false
		}
		step := p.paths[path]
		path = step.suffix
		if path == 0 {
			break
		}
		for _, v := range p.versions[at.first : at.last+1] {
			if v[step.field] != p.root {
				return false
			}
		}
		for _, v := range p.versions[p.fixed+1:] {
			if v[step.field] != p.root {
				return false
			}
		}
		at.first--
		if !p.repeated() {
			at.last--
		}
	}
	return true
}

// Resolve the base before interning any path. Unrelated fields of
// the same type cannot impose storage requirements on this root.
func (p *recordSnapshot) resolve(n ir.Node, at snapshotInterval) (snapshotRead, bool) {
	use := n
	var chain []*types.Field
	for {
		sel, ok := n.(*ir.SelectorExpr)
		if !ok {
			break
		}
		if projectionBase(sel) == nil || !types.Identical(sel.X.Type(), p.root.Type()) || !slices.Contains(p.root.Type().Elem().Fields(), sel.Selection) {
			return snapshotRead{}, false
		}
		chain = append(chain, sel.Selection)
		n = sel.X
	}
	x, ok := n.(*ir.Name)
	if !ok {
		return snapshotRead{}, false
	}
	if x != p.root {
		at, ok = p.names[x]
		if !ok {
			return snapshotRead{}, false
		}
	}
	if at.first < 0 {
		return snapshotRead{}, false
	}
	var path int
	for _, f := range chain {
		path = p.intern(snapshotPath{f, path})
	}
	if !p.defined(path, at) {
		reject(use, "snapshot projection may cross a nil link before or after replacement")
		return snapshotRead{}, false
	}
	return snapshotRead{x, path}, true
}

func (p *recordSnapshot) inspect(fn *ir.Func, stmt ir.Node, at snapshotInterval) bool {
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		switch v := n.(type) {
		case *ir.AssignStmt:
			if p.stores[v] != 0 {
				return at.first < 0
			}
			y, _ := v.Y.(*ir.Name)
			versions, alias := p.names[y]
			if y == p.root || alias {
				x := recordLocal(fn, v)
				if at.first < 0 || x == nil || v.Op() != ir.OAS || !v.Def || x.Defn != v || !recordDecl(v, x) || ir.Reassigned(x) || !types.Identical(x.Type(), p.root.Type()) {
					return true
				}
				if y == p.root {
					versions = at
				}
				p.names[x] = versions
				return false
			}
		case *ir.BinaryExpr:
			if (v.Op() == ir.OEQ || v.Op() == ir.ONE) && len(v.Init()) == 0 && v.RType == nil && types.Identical(v.X.Type(), p.root.Type()) {
				var sides [2]snapshotRead
				for i, side := range []ir.Node{v.X, v.Y} {
					if side.Op() == ir.ONIL && len(side.Init()) == 0 {
						continue
					}
					read, ok := p.resolve(side, at)
					if !ok {
						return ir.DoChildrenWithHidden(v, invalid)
					}
					sides[i] = read
				}
				if p.repeated() && sides[0].name != nil && sides[1].name != nil {
					reject(v, "pointer equality requires distinct identities for repeated publications")
					return true
				}
				p.comparisons[v] = sides
				return false
			}
		case *ir.Name:
			_, alias := p.names[v.Canonical()]
			return alias || v == p.root
		case *ir.SelectorExpr:
			if scalar(v.Type()) {
				if read, ok := p.resolve(v, at); ok {
					p.reads[v] = read
					return false
				}
			}
		}
		// Do not turn a write through a pointer into a write to one copy.
		var writes bool
		storageTargets(n, func(dst ir.Node) {
			if ir.Any(dst, func(part ir.Node) bool {
				x, _ := part.(*ir.Name)
				_, alias := p.names[x]
				return alias || x == p.root
			}) {
				reject(dst, "a published snapshot must remain immutable and cannot be addressed")
				writes = true
			}
		})
		return writes || ir.DoChildrenWithHidden(n, invalid)
	}
	return !invalid(stmt)
}

func (p *recordSnapshot) apply(pkg *ir.Package) {
	fields := make([]*types.Field, len(p.paths))
	for i, path := range p.paths {
		t := types.Types[types.TINT]
		if path.field != nil {
			for path.suffix != 0 {
				path = p.paths[path.suffix]
			}
			if !path.field.Type.IsPtr() {
				t = path.field.Type
			}
		}
		fields[i] = types.NewField(p.root.Pos(), typecheck.LookupNum("Slot", i), t)
	}
	layout := types.NewStruct(fields)
	types.CalcSize(layout)
	if !packageField(layout) {
		return
	}
	p.root.SetType(layout)
	for x := range p.names {
		x.SetType(layout)
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if as, ok := n.(*ir.AssignStmt); ok && p.stores[as] != 0 {
			id := p.stores[as]
			values := p.versions[id]
			elts := ir.Nodes{ir.NewStructKeyExpr(n.Pos(), fields[0], ir.NewInt(n.Pos(), int64(id)))}
			for i, path := range p.paths[1:] {
				v := values[path.field]
				if v == nil || v.Op() == ir.ONIL {
					continue
				}
				if v == p.root {
					v = versionPart(p.root, path.suffix)
				}
				elts.Append(ir.NewStructKeyExpr(v.Pos(), fields[i+1], v))
			}
			as.Y = typecheck.Expr(ir.NewCompLitExpr(n.Pos(), ir.OCOMPLIT, layout, elts))
			return as
		}
		if read, ok := p.reads[n]; ok {
			return versionPart(read.name, read.slot)
		}
		if cmp, ok := n.(*ir.BinaryExpr); ok {
			if sides, ok := p.comparisons[cmp]; ok {
				for i, operand := range []*ir.Node{&cmp.X, &cmp.Y} {
					r := sides[i]
					if r.name == nil {
						*operand = typecheck.DefaultLit(ir.NewInt(n.Pos(), 0), types.Types[types.TINT])
					} else {
						*operand = versionPart(r.name, r.slot)
					}
				}
				return cmp
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() { ir.EditChildrenWithHidden(fn, edit) })
	}
}

// The worker tree supplies a lower bound on the versions visible
// to each reader. Even an early reader may observe the last store.
// No snapshot is exempt from the subsequent lock and race audits.
func lowerRecordSnapshots(pkg *ir.Package, roots []*ir.Name) {
	if !slices.ContainsFunc(roots, func(x *ir.Name) bool { return snapshotType(x.Type()) }) {
		return
	}
	var main *ir.Func
	for _, fn := range pkg.Funcs {
		if frameMain(fn) {
			main = fn
			break
		}
	}
	if main == nil || !entryFrame(main) || anyWithHidden(main, func(n ir.Node) bool { return n.Op() == ir.OGOTO }) {
		return
	}
	workers := make(workerRoots)
	var tasks taskChecks
	if !tasks.walkWorkers(main, func(fn *ir.Func, _, _ *ir.RangeStmt, origin workerOrigin) { workers[fn] = origin }) {
		return
	}
next:
	for _, x := range roots {
		if !snapshotType(x.Type()) {
			continue
		}
		p := recordSnapshot{
			root:        x,
			stores:      make(map[*ir.AssignStmt]int),
			versions:    []map[*types.Field]ir.Node{nil},
			indices:     make(map[snapshotPath]int),
			paths:       []snapshotPath{{}},
			names:       make(map[*ir.Name]snapshotInterval),
			reads:       make(map[ir.Node]snapshotRead),
			comparisons: make(map[*ir.BinaryExpr][2]snapshotRead),
		}
		if !p.collect(pkg, main) {
			continue
		}
		positions := make(map[*ir.GoDeferStmt]int)
		version := 0
		for _, stmt := range main.Body {
			ir.Visit(stmt, func(n ir.Node) {
				if goStmt, ok := n.(*ir.GoDeferStmt); ok && goStmt.Op() == ir.OGO {
					positions[goStmt] = version
				}
			})
			if !p.inspect(main, stmt, snapshotInterval{version, version}) {
				continue next
			}
			as, _ := stmt.(*ir.AssignStmt)
			if id := p.stores[as]; id != 0 {
				version = id
			}
		}
		for _, fn := range pkg.Funcs {
			if fn == main {
				continue
			}
			at := snapshotInterval{-1, -1}
			if first, ok := positions[workers[fn].root]; ok {
				at = snapshotInterval{first, version}
			}
			for _, stmt := range fn.Body {
				if !p.inspect(fn, stmt, at) {
					continue next
				}
			}
		}
		for _, fn := range pkg.Funcs {
			for _, v := range fn.ClosureVars {
				if _, exists := p.names[v.Canonical()]; exists {
					continue next
				}
			}
		}
		p.apply(pkg)
	}
}

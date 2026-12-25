// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
	"go/token"
	"slices"
)

// frozenTables maps a package table or an immutable projection to its
// literal. A table consists of scalar fields and slices of pointer-free
// data. Its storage belongs to the program image for the entire run.
// Neither the table nor a function specialized to it may be exported.
type frozenTables map[*ir.Name]frozenSet

// A missing slice field contributes a nil (zero-length) literal.
// Keep its position so related fields are always read from the same
// record, even when callers use different tables.
type frozenSet []*ir.CompLitExpr

func frozenLiteral(n ir.Node) *ir.CompLitExpr {
	addr, ok := n.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || len(addr.Init()) != 0 || !recordReceiver(addr.Type()) {
		return nil
	}
	lit, ok := addr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
		return nil
	}
	for _, f := range lit.Type().Fields() {
		if !scalar(f.Type) && !view(f.Type) {
			return nil
		}
	}
	for _, e := range lit.List {
		k, ok := e.(*ir.StructKeyExpr)
		if !ok || len(k.Init()) != 0 || len(k.Value.Init()) != 0 || !slices.Contains(lit.Type().Fields(), k.Field) {
			return nil
		}
		if scalar(k.Field.Type) && k.Value.Op() == ir.OLITERAL {
			continue
		}
		if !view(k.Field.Type) || k.Value.Op() != ir.OSLICELIT || !constantElements(k.Value) {
			return nil
		}
	}
	return lit
}

// tableLengths records only slice headers whose initialization cannot
// race a read in this package. Imported headers have no local proof.
type tableLengths map[*ir.Name]int64

// Restrict table dependencies to static initialization. No call can
// observe a zero pointer or header before its initializer executes.
func collectTables(pkg *ir.Package, roots map[string]bool) (frozenTables, tableLengths) {
	// Without a selection of dependency roots every exported name
	// is visible. Keep the same restriction for executables so a table
	// never depends on whether its package can be imported.
	full := roots == nil || types.LocalPkg.Name == "main"
	var tables frozenTables
	var lengths tableLengths
	// A later dynamic initializer can read earlier immutable tables,
	// but it might also observe the zero header of a later one. Stop
	// recording facts at that boundary. The ordinary checks still
	// validate every subsequent read, write and initializer.
initializers:
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.Y == nil || len(as.Init()) != 0 || len(as.Y.Init()) != 0 {
				break initializers
			}
			v, ok := as.X.(*ir.Name)
			if !ok || v.Class != ir.PEXTERN || v.Sym().Pkg != types.LocalPkg || v.Defn != as {
				break initializers
			}
			if staticTable(v) {
				if v.Type().IsSlice() {
					// Keep these proofs separate from the private tables.
					// Their elements can contain static pointers and they
					// need not be private to the package.
					if lengths == nil {
						lengths = make(tableLengths)
					}
					if staticBytes(as.Y) {
						lengths[v] = int64(len(ir.StringVal(as.Y.(*ir.ConvExpr).X)))
					} else {
						lengths[v] = as.Y.(*ir.CompLitExpr).Len
					}
				}
				continue
			}
			if constantTable(as.Y) || packageText(v) || scalar(v.Type()) && as.Y.Op() == ir.OLITERAL {
				continue
			}
			if v.Sym().Linkname != "" || v.Embed != nil ||
				roots[v.Sym().Name] || full && types.IsExported(v.Sym().Name) {
				break initializers
			}
			lit := frozenLiteral(as.Y)
			// A private value record has a stable address just like an
			// array in the program image. Preserve its identity and
			// admit the address only for checked, read-only calls.
			if v.Addrtaken() {
				if !v.Type().IsStruct() || !packageField(v.Type()) || types.IsExported(v.Sym().Name) ||
					as.Y.Op() != ir.OSTRUCTLIT || !constantElements(as.Y) {
					break initializers
				}
				lit = as.Y.(*ir.CompLitExpr)
			}
			if view(v.Type()) && as.Y.Op() == ir.OSLICELIT && constantElements(as.Y) {
				lit = as.Y.(*ir.CompLitExpr)
			}
			if src, ok := as.Y.(*ir.Name); ok {
				if src.Class == ir.PEXTERN && len(tables[src]) == 1 {
					lit = tables[src][0]
				}
			}
			if lit == nil {
				break initializers
			}
			if tables == nil {
				tables = make(frozenTables)
			}
			tables[v] = frozenSet{lit}
		}
	}
	if len(tables) == 0 {
		return nil, lengths
	}
	// A private parameter is specialized only if every call supplies a
	// known table. Check the arguments again in the ordinary call pass.
	incoming := make(map[*ir.Name]ir.Nodes)
	for _, fn := range pkg.Funcs {
		ir.VisitList(fn.Body, func(v ir.Node) {
			target := directTarget(v)
			if target == nil || !concreteBody(target) || types.IsExported(target.Sym().Name) {
				return
			}
			call := v.(*ir.CallExpr)
			if len(call.Args) != target.Type().NumParams() {
				return
			}
			for i, f := range target.Type().Params() {
				p, ok := f.Nname.(*ir.Name)
				if !ok || p == nil || p.Curfn != target || p.Class != ir.PPARAM || !recordReceiver(p.Type()) && !view(p.Type()) {
					continue
				}
				incoming[p] = append(incoming[p], call.Args[i])
			}
		})
	}
	for p, args := range incoming {
		if recordReceiver(p.Type()) {
			tables.collect(p, args, func(n ir.Node) frozenSet {
				if v, ok := n.(*ir.Name); ok && v.Class == ir.PEXTERN && v.Type().IsPtr() && v.Type().Elem() == p.Type().Elem() {
					return tables[v]
				}
				return nil
			})
		}
	}
	for _, fn := range pkg.Funcs {
		for _, v := range fn.Dcl {
			if v.Class != ir.PAUTO || !view(v.Type()) || v.Curfn != fn || v.IsClosureVar() {
				continue
			}
			def, ok := v.Defn.(*ir.AssignStmt)
			if !ok || def.X != v || !def.Def {
				continue
			}
			if s := tables.field(def.Y); s != nil && !ir.Reassigned(v) {
				for _, lit := range tables[s.X.(*ir.Name)] {
					rows, _ := literalField(lit, s.Selection).(*ir.CompLitExpr)
					tables[v] = append(tables[v], rows)
				}
			}
		}
	}
	// A helper may forward a frozen parameter. Wait until all inputs
	// are known, and leave cycles without a proof unspecialized.
	for {
		before := len(tables)
		for p, args := range incoming {
			if view(p.Type()) && tables[p] == nil {
				tables.collect(p, args, tables.rows)
			}
		}
		if len(tables) == before {
			break
		}
	}
	for p := range tables {
		if p.Class == ir.PPARAM {
			fn := p.Curfn
			fact := pkg.OwnershipSummaries[fn]
			fact.Frozen = true
			saveSummary(pkg, fn, fact)
		}
	}
	return tables, lengths
}

// recordAddress identifies a direct borrow of the whole record. Field
// addresses and indirect aliases do not carry this proof.
func (t frozenTables) recordAddress(n ir.Node) *ir.Name {
	addr, ok := n.(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
		return nil
	}
	x, ok := addr.X.(*ir.Name)
	if !ok || x.Class != ir.PEXTERN || !x.Type().IsStruct() || len(t[x]) != 1 {
		return nil
	}
	return x
}

// A proven parameter may compare its identity with a package record.
// The operand stays a pointer comparison, including for equal contents.
func (c *checker) recordIdentity(a, b ir.Node) bool {
	if c.tables.recordAddress(a) == nil || a.Type() != b.Type() {
		return false
	}
	if c.tables.recordAddress(b) != nil {
		return true
	}
	x, ok := b.(*ir.Name)
	return ok && x.Class == ir.PPARAM && x.Curfn == c.fn && c.live[x] == -1 && !ir.Reassigned(x)
}

func (t frozenTables) collect(p *ir.Name, args ir.Nodes, source func(ir.Node) frozenSet) {
	var all frozenSet
	for _, arg := range args {
		set := source(arg)
		if len(set) == 0 {
			return
		}
		for _, lit := range set {
			if !slices.Contains(all, lit) {
				all = append(all, lit)
			}
		}
	}
	if !ir.Reassigned(p) {
		t[p] = all
	}
}

func (t frozenTables) field(n ir.Node) *ir.SelectorExpr {
	s, ok := n.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.ODOTPTR || len(s.Init()) != 0 {
		return nil
	}
	p, ok := s.X.(*ir.Name)
	if !ok || p.Class != ir.PPARAM || t[p] == nil || !recordReceiver(p.Type()) || !slices.Contains(p.Type().Elem().Fields(), s.Selection) {
		return nil
	}
	return s
}

func literalField(lit *ir.CompLitExpr, f *types.Field) ir.Node {
	for _, e := range lit.List {
		if k, ok := e.(*ir.StructKeyExpr); ok && k.Field == f {
			return k.Value
		}
	}
	return nil
}

// A package slice with a static initializer has a fixed header. Only
// allow reads and calls with verified effects.
// In particular it must never enter the set of movable local owners.
func (t frozenTables) global(n ir.Node) bool {
	x, ok := n.(*ir.Name)
	return ok && x.Class == ir.PEXTERN && view(x.Type()) && len(t[x]) == 1
}

// lendTable handles a helper that can receive either a package table
// or an ordinary slice. Propagate writes through the formal parameter
// so that even an indirect mutation of static storage is rejected.
func (c *checker) lendTable(table *ir.Name, fn *ir.Func, i int) bool {
	// Shape bodies are shared across instantiations. Only propagate
	// effects from a body checked here. Never specialize the shape to
	// this table or assume its length in another instantiation.
	shape := fn.Type().HasShape() && fn.Type().Recv() == nil && plainResults(fn.Type()) && len(fn.Body) > 0
	if !c.functions[fn] || !shape && (!concreteBody(fn) || !copyResults(fn.Type()) && !elementLookup(fn)) {
		return false
	}
	params := fn.Type().RecvParams()
	if i >= len(params) {
		return false
	}
	p, _ := params[i].Nname.(*ir.Name)
	if p == nil || p.Curfn != fn || p.Class != ir.PPARAM || !view(p.Type()) || !types.Identical(p.Type().Elem(), table.Type().Elem()) {
		return false
	}
	c.effects.pass(table, p)
	return true
}

func (t frozenTables) rows(n ir.Node) frozenSet {
	if t.global(n) {
		return t[n.(*ir.Name)]
	}
	if s, ok := n.(*ir.SliceExpr); ok && s.Op() == ir.OSLICE {
		n = s.X
	}
	v, ok := n.(*ir.Name)
	if !ok || v.Class != ir.PAUTO && v.Class != ir.PPARAM || !view(v.Type()) {
		return nil
	}
	return t[v]
}

// frozenBinding returns the initializer of a local whose value cannot
// change between its definition and this use.
func frozenBinding(n ir.Node) ir.Node {
	x, ok := n.(*ir.Name)
	if !ok || x.Op() != ir.ONAME || x.Class != ir.PAUTO || x.IsClosureVar() {
		return nil
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x || as.Y == nil || !types.Identical(x.Type(), as.Y.Type()) || ir.Reassigned(x) {
		return nil
	}
	return as.Y
}

// Only a dense literal with an explicit nonzero field in every row
// proves a divisor safe. A read through an element pointer also needs
// a read-only source, checked by the package write-effect analysis.
func (t frozenTables) column(n ir.Node) (constant.Value, bool) {
	// Operand ordering can save the divisor in a local before the
	// division. Require the snapshot and the row to be immutable.
	if n.Op() == ir.ONAME && n.Type().IsInteger() {
		n = frozenBinding(n)
	}
	s, ok := n.(*ir.SelectorExpr)
	if !ok || !s.Type().IsInteger() || s.Op() != ir.ODOT && s.Op() != ir.ODOTPTR || len(s.Init()) != 0 {
		return nil, false
	}
	value := frozenBinding(s.X)
	if a, ok := value.(*ir.AddrExpr); ok && a.Op() == ir.OADDR {
		value = a.X
	}
	idx, ok := value.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX {
		return nil, false
	}
	rows, ok := idx.X.(*ir.Name)
	if !ok || !view(rows.Type()) || len(t[rows]) == 0 {
		return nil, false
	}
	return t[rows].columnFacts(s.Selection)
}

// columnFacts returns a common nonzero value, if present, and whether
// division by this column is safe for every row of every possible table.
func (set frozenSet) columnFacts(field *types.Field) (constant.Value, bool) {
	var first constant.Value
	uniform := true
	for _, lit := range set {
		if lit == nil {
			continue
		}
		if lit.Len != int64(len(lit.List)) {
			return nil, false
		}
		for _, e := range lit.List {
			row, ok := e.(*ir.CompLitExpr)
			if !ok || row.Op() != ir.OSTRUCTLIT {
				return nil, false
			}
			f := literalField(row, field)
			if f == nil || f.Op() != ir.OLITERAL || ir.IsZero(f) {
				return nil, false
			}
			if first == nil {
				first = f.Val()
			} else if !constant.Compare(first, token.EQL, f.Val()) {
				uniform = false
			}
		}
	}
	if !uniform {
		return nil, true
	}
	// Known empty tables have no zero divisor. A use must still
	// pass the independent bounds check at the row binding. There
	// is no constant to substitute in that case. An absent set of
	// possible tables proves nothing.
	return first, len(set) != 0
}

// Keep the index operation (and all of its effects) at the original
// binding. Only replace a later field load if every possible row has
// the same literal. With optimizations disabled keep the ordinary load.
func (t frozenTables) checkColumn(n *ir.BinaryExpr) {
	var operand *ir.Node
	switch n.Op() {
	case ir.ODIV, ir.OMOD:
		operand = &n.Y
	case ir.OEQ, ir.ONE:
		if n.Y.Op() != ir.OLITERAL || base.Flag.N != 0 {
			return
		}
		operand = &n.X
	default:
		return
	}
	v := *operand
	lit, nonzero := t.column(v)
	if nonzero && (n.Op() == ir.ODIV || n.Op() == ir.OMOD) {
		n.SetBounded(true)
	}
	if lit != nil && base.Flag.N == 0 {
		*operand = ir.NewBasicLit(v.Pos(), v.Type(), lit)
	}
}

func (t frozenTables) argument(p *ir.Name, a ir.Node, deferred bool) bool {
	set := t[p]
	if len(set) == 0 {
		return false
	}
	if recordReceiver(p.Type()) {
		x, ok := a.(*ir.Name)
		if !ok || x.Class != ir.PEXTERN || len(t[x]) != 1 || !slices.Contains(set, t[x][0]) || deferred {
			reject(a, "expected a direct frozen table argument")
		}
		return true
	}
	rows := t.rows(a)
	if len(rows) == 0 || slices.ContainsFunc(rows, func(v *ir.CompLitExpr) bool { return !slices.Contains(set, v) }) {
		reject(a, "expected rows of a frozen table")
	}
	if t.global(a) {
		if deferred {
			reject(a, "cannot defer a frozen table borrow")
		}
		// A write through p itself is rejected by effects.check.
		return true
	}
	return false // also check bounds and propagate write effects
}

func rowCount(lit *ir.CompLitExpr) int64 {
	if lit == nil {
		return 0
	}
	return lit.Len
}

// A suffix s[off:] may use a different offset in each caller. Match
// the offset and the slice by their common table parameter, checking
// each pair independently before taking a minimum across callers.
func (t frozenTables) suffix(n *ir.SliceExpr, x *ir.Name) (extent, bool) {
	if x.Class != ir.PAUTO || t[x] == nil || n.Low == nil || n.High != nil || n.Max != nil || n.Op() != ir.OSLICE {
		return extent{}, false
	}
	i, ok := n.Low.(*ir.Name)
	if !ok || i.Curfn != x.Curfn || i.Class != ir.PAUTO || i.IsClosureVar() || ir.Reassigned(i) {
		return extent{}, false
	}
	as, ok := i.Defn.(*ir.AssignStmt)
	if !ok || as.X != i || !as.Def {
		return extent{}, false
	}
	off := t.field(as.Y)
	def, ok := x.Defn.(*ir.AssignStmt)
	if !ok || def.X != x || !def.Def {
		return extent{}, false
	}
	rows := t.field(def.Y)
	if off == nil || rows == nil || off.X != rows.X {
		return extent{}, false
	}
	var length int64
	records := t[off.X.(*ir.Name)]
	if len(records) != len(t[x]) {
		return extent{}, false
	}
	for k, table := range records {
		start := bound(literalField(table, off.Selection), 0)
		end := rowCount(t[x][k])
		if start < 0 || start > end {
			return extent{}, false
		}
		if k == 0 || end-start < length {
			length = end - start
		}
	}
	n.SetBounded(true)
	return extent{length, length}, true
}

// A private table header cannot change after static initialization.
// Forward a local copy to the table so every use, including a call,
// must pass the same read-only checks as a direct reference.
func (t frozenTables) foldAliases(fn *ir.Func) {
	var aliases map[*ir.Name]*ir.Name
	rewriteStatements(fn, func(n ir.Node) ir.Nodes {
		as, ok := n.(*ir.AssignListStmt)
		if !ok || !slices.ContainsFunc(as.Rhs, t.global) || !independentDecls(fn, as, t) {
			return nil
		}
		return splitDecls(as)
	})
	writes := indexOracle(fn)
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || !sourceName(fn, x) || x.Addrtaken() {
			continue
		}
		as, ok := x.Defn.(*ir.AssignStmt)
		if !ok || !as.Def || as.X != x || !t.global(as.Y) || len(as.Init()) != 1 || !types.IdenticalStrict(x.Type(), as.Y.Type()) {
			continue
		}
		decl, ok := as.Init()[0].(*ir.Decl)
		if !ok || decl.X != x || len(decl.Init()) != 0 || writes().Reassigned(x) {
			continue
		}
		if aliases == nil {
			aliases = make(map[*ir.Name]*ir.Name)
		}
		aliases[x] = as.Y.(*ir.Name)
	}
	if len(aliases) > 0 && !ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OCLOSURE }) {
		substituteAliases(fn, aliases)
	}
}

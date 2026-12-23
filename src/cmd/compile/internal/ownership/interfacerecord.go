// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Interface specialization and error inference both operate on local
// names. Expose their slots before either pass builds its forwarding
// graph. Follow inline fields only. Pointer edges lead to independent
// allocations and can point back to this same record type.
type interfaceRecordTypes map[*types.Type]bool

func (m interfaceRecordTypes) contains(t *types.Type) bool {
	if t == types.ErrorType || interfaceParameterType(t) {
		return true
	}
	if !t.IsStruct() && !t.IsArray() {
		return false
	}
	if found, ok := m[t]; ok {
		return found
	}
	var found bool
	if t.IsArray() {
		found = m.contains(t.Elem())
	} else {
		for _, f := range t.Fields() {
			if m.contains(f.Type) {
				found = true
				break
			}
		}
	}
	m[t] = found
	return found
}

func (m interfaceRecordTypes) selectRoots(fn *ir.Func) recordSelection {
	var roots recordSelection
	for _, x := range fn.Dcl {
		if x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
			continue
		}
		t := x.Type()
		if t.IsPtr() {
			t = t.Elem()
		}
		if (t.IsStruct() || t.IsArray()) && m.contains(t) {
			if roots == nil {
				roots = make(recordSelection)
			}
			roots[x] = true
		}
	}
	return roots
}

// TemplateOrigins selects candidate receivers while the unified reader
// still sees intact records. This is only a specialization hint. The
// interface pass must prove all assignments after splitting the fields.
// Cache definitions and explicit literal entries, including misses, so
// copying a large table or projecting a shared prefix is inexpensive.
type TemplateOrigins struct {
	values   map[ir.Node]ir.Node
	literals map[*ir.CompLitExpr]map[recordKey]ir.Node
}

// Lookup follows local definitions and inline fields to a possible
// interface conversion. Never substitute the value at the call site.
func (o *TemplateOrigins) Lookup(n ir.Node) ir.Node {
	if n == nil {
		return nil
	}
	if v, ok := o.values[n]; ok {
		return v
	}
	if o.values == nil {
		o.values = make(map[ir.Node]ir.Node)
	}
	o.values[n] = nil
	v := o.origin(n)
	o.values[n] = v
	return v
}

func (o *TemplateOrigins) origin(n ir.Node) ir.Node {
	if x, ok := n.(*ir.Name); ok {
		if x.Class != ir.PAUTO {
			return x
		}
		switch as := x.Defn.(type) {
		case *ir.AssignStmt:
			if as.Def && as.X == x {
				return o.Lookup(as.Y)
			}
		case *ir.AssignListStmt:
			// Each new name has its own input in an ordinary short
			// declaration. Cache the group in one pass. An assignment
			// to an existing name cannot establish its origin, and a
			// tuple producer has no separate operands to follow.
			if as.Def && as.Op() == ir.OAS2 && len(as.Lhs) == len(as.Rhs) {
				for i, dst := range as.Lhs {
					if v, ok := dst.(*ir.Name); ok && v.Class == ir.PAUTO && v.Defn == as {
						o.values[v] = o.Lookup(as.Rhs[i])
					}
				}
				return o.values[x]
			}
		}
		return x
	}
	base, key := recordStep(n)
	if base == nil {
		return n
	}
	lit, ok := o.Lookup(base).(*ir.CompLitExpr)
	if !ok {
		return nil
	}
	fields := o.literals[lit]
	if fields == nil {
		if o.literals == nil {
			o.literals = make(map[*ir.CompLitExpr]map[recordKey]ir.Node)
		}
		fields = make(map[recordKey]ir.Node, len(lit.List))
		var next int64
		for _, elt := range lit.List {
			k, v := literalElement(lit, elt, next)
			if v == nil {
				return nil
			}
			fields[k] = v
			next = k.index + 1
		}
		o.literals[lit] = fields
	}
	return o.Lookup(fields[key])
}

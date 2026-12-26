// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Expose dispatch fields before their consumers are specialized.
// Both passes share the same projections and drop obligations. Follow
// inline paths only: a pointer may lead back to the same record type.
type dispatchKind uint8

const (
	functionField dispatchKind = 1 << iota
	interfaceField
)

type dispatchRecords struct {
	placed    map[*ir.Func]bool // records built from expanded parameters
	fields    map[*types.Type]dispatchKind
	projected ir.NameSet // receivers exposed by checked method expansion
	promoted  promotedSlices
	slots     map[*ir.Func]*ownerSlotPlan
}

func (d *dispatchRecords) kind(t *types.Type) dispatchKind {
	switch {
	case t.Kind() == types.TFUNC:
		return functionField
	case t == types.ErrorType || templateParameter(t):
		return interfaceField
	case !t.IsStruct() && !t.IsArray():
		return 0
	}
	if k, ok := d.fields[t]; ok {
		return k
	}
	var k dispatchKind
	if t.IsArray() {
		k = d.kind(t.Elem())
	} else {
		for _, f := range t.Fields() {
			k |= d.kind(f.Type)
		}
	}
	d.fields[t] = k
	return k
}

func (d *dispatchRecords) split(fn *ir.Func, want dispatchKind) dispatchKind {
	return d.splitExcept(fn, want, nil)
}

func (d *dispatchRecords) splitExcept(fn *ir.Func, want dispatchKind, keep ir.NameSet) dispatchKind {
	var found dispatchKind
	var roots ir.NameSet
	for _, x := range fn.Dcl {
		if keep.Has(x) || x.Class != ir.PAUTO || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
			continue
		}
		t := x.Type()
		if t.IsPtr() {
			t = t.Elem()
		}
		if t.IsStruct() || t.IsArray() {
			if k := d.kind(t); k&want != 0 || d.projected.Has(x) {
				found |= k
				roots.Add(x)
			}
		}
	}
	if len(roots) == 0 {
		return 0
	}
	plan := d.slots[fn]
	if plan == nil {
		plan = new(ownerSlotPlan)
	}
	ir.WithFunc(fn, func() { recordSelection{only: roots}.lowerLocalRecords(fn, d.promoted, plan) })
	if plan.drops != nil {
		d.slots[fn] = plan
	}
	return found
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

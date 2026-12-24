// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/objabi"
)

// publishedValues finds private, pointer-free values that cannot change
// after package initialization. Startup completes before main can launch
// any worker. Keep the original storage and the exact initialization
// order, including calls and reads of earlier initializers.
//
// Only the linker can establish publication across importers. An
// address would likewise hide a mutation.
func publishedValues(pkg *ir.Package) map[*ir.Name]bool {
	var values map[*ir.Name]bool
	for _, x := range pkg.Externs {
		if x.Op() == ir.ONAME && x.Sym().Pkg == types.LocalPkg && !types.IsExported(x.Sym().Name) && packageValue(x) {
			if values == nil {
				values = make(map[*ir.Name]bool)
			}
			values[x] = true
		}
	}
	for _, fn := range pkg.Funcs {
		if len(values) == 0 {
			return nil
		}
		if slices.Contains(pkg.Inits, fn) {
			continue
		}
		var visit func(ir.Node) bool
		visit = func(n ir.Node) bool {
			packageWrites(n, func(x *ir.Name) { delete(values, x) })
			return ir.DoChildrenWithHidden(n, visit)
		}
		for _, stmt := range fn.Body {
			visit(stmt)
		}
	}
	return values
}

// A write to part of a record excludes the whole record. Count implicit
// assignments (including range and receive targets) and check for new
// aliases as well. Repeat on the final IR before setting the symbol flags.
func packageWrites(n ir.Node, write func(*ir.Name)) {
	storageWrites(n, func(x *ir.Name) {
		if x.Class == ir.PEXTERN {
			write(x)
		}
	})
}

func storageWrites(n ir.Node, write func(*ir.Name)) {
	storageTargets(n, func(v ir.Node) {
		if x, ok := ir.OuterValue(v).(*ir.Name); ok {
			write(x)
		}
	})
}

// Keep the destination intact for analyses that distinguish a write
// through a pointer from a change to the pointer itself.
func storageTargets(n ir.Node, visit func(ir.Node)) {
	target := func(v ir.Node) {
		if v != nil {
			visit(v)
		}
	}
	switch n := n.(type) {
	case *ir.AssignStmt:
		target(n.X)
	case *ir.AssignListStmt:
		for _, v := range n.Lhs {
			target(v)
		}
	case *ir.AssignOpStmt:
		target(n.X)
	case *ir.RangeStmt:
		target(n.Key)
		target(n.Value)
	case *ir.AddrExpr:
		target(n.X)
	}
}

// A package may only certify its own reads. Keep FuncFlagGlobal set
// until the linker has checked every other reference to that storage.
// A field assignment or address disqualifies the entire variable for
// this function, even if the read came first.
type packageReads struct {
	written map[*obj.LSym]bool
	order   []*obj.LSym
	records map[*obj.LSym]int64
}

// Key by linker identity so inlined and imported references to one
// declaration always agree. Emit in first-use order for reproducibility.
func (r *packageReads) access(x *ir.Name, write bool) {
	if !types.IsExported(x.Sym().Name) || !write && !packageValue(x) && !staticRecord(x) {
		return
	}
	if r.written == nil {
		r.written = make(map[*obj.LSym]bool)
	}
	sym := x.Linksym()
	if staticRecord(x) {
		if r.records == nil {
			r.records = make(map[*obj.LSym]int64)
		}
		r.records[sym] = x.Type().Elem().Size()
	}
	if _, seen := r.written[sym]; !seen {
		r.order = append(r.order, sym)
	}
	r.written[sym] = r.written[sym] || write
}

func (r *packageReads) emit(fn *ir.Func) {
	for _, sym := range r.order {
		if !r.written[sym] {
			fn.LSym.AddRel(base.Ctxt, obj.Reloc{Type: objabi.R_OWNERSHIPREAD, Sym: sym, Add: r.records[sym]})
		}
	}
}

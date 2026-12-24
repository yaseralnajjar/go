// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

func staticRecord(x *ir.Name) bool {
	return x != nil && x.Class == ir.PEXTERN && typecheck.Target != nil && typecheck.Target.PackageOwnership != nil && typecheck.Target.OwnershipStaticRecords.Has(x)
}

func staticRecordType(x *ir.Name) bool {
	return x.Class == ir.PEXTERN && x.Sym() != nil && x.Sym().Pkg != nil && types.IsExported(x.Sym().Name) &&
		x.Sym().Linkname == "" && x.Embed == nil && !x.Addrtaken() && x.Type() != nil && pointer(x.Type()) &&
		x.Type().Elem().IsStruct() && packageField(x.Type().Elem())
}

// ImportStaticRecord checks the source declaration against the exported
// promise. The linker checks the address and its backing data separately.
func ImportStaticRecord(pkg *ir.Package, x *ir.Name) bool {
	if !staticRecordType(x) || x.Sym().Pkg == types.LocalPkg {
		return false
	}
	pkg.OwnershipStaticRecords.Add(x)
	return true
}

// An exported pointer retains its original identity. Only the compiler's
// package initializer can establish the binding. Restrict candidates to
// constant struct literals so that staticinit supplies the entire object
// before any Go code runs. Check all transfers as read-only borrows.
func collectStaticRecords(pkg *ir.Package) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || as.Op() != ir.OAS || len(as.Init()) != 0 || as.Y == nil {
				continue
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Defn != as || !staticRecordType(x) || x.Sym().Pkg != types.LocalPkg || x.Type() != as.Y.Type() {
				continue
			}
			if lit := literalInitializer(as.Y); lit != nil && constantElements(lit) {
				pkg.OwnershipStaticRecords.Add(x)
			}
		}
	}
}

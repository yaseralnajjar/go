// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A private descriptor can be shared across accessors if its initializer
// only describes a type. Stop before any code that could observe a nil
// binding through dynamic dispatch. The post-fold walk requires every
// use to disappear, including assignments and address taking.
func staticDescriptors(pkg *ir.Package) map[*ir.Name]reflectionQuery {
	var b reflectionBindings
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, stmt := range fn.Body {
			as, ok := stmt.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || as.Y == nil {
				break
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Defn != as || x.Embed != nil || x.Sym().Linkname != "" {
				break
			}
			if !descriptorType(x.Type()) || x.Addrtaken() || types.IsExported(x.Sym().Name) || pkg.OwnershipGenericGlobals[x.Sym().Name] {
				if !inertValue(as.Y, nil) {
					break
				}
				continue
			}
			q, ok := b.query(as.Y)
			if !ok || q.input != nil && !reflectionConstant(q.input) {
				break
			}
			q.input = nil
			if b.globals == nil {
				b.globals = make(map[*ir.Name]reflectionQuery)
			}
			b.globals[x] = q
		}
		if len(b.globals) == 0 {
			return nil
		}
		fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok {
				return false
			}
			x, _ := as.X.(*ir.Name)
			_, bound := b.globals[x]
			return bound && x.Defn == as
		})
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { _, ok := b.globals[x]; return ok })
		return b.globals
	}
	return nil
}

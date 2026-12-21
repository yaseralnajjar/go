// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"internal/buildcfg"
)

// checkInputs also runs for direct compiler invocations. Package-wide
// options have no source position. base.Pos may still name the last
// declaration read by the unified reader.
func checkInputs(pkg *ir.Package) {
	switch {
	case base.Debug.VariableMakeThreshold != 32 || base.VariableMakeHash != nil:
		// A checked body must use the same small-buffer policy as every
		// ordinary inlining of its source, including in other packages.
		base.ErrorfAt(src.NoXPos, 0, "ownership: requires the default stack-buffer policy")
	case base.Flag.B != 0:
		base.ErrorfAt(src.NoXPos, 0, "ownership: bounds checks must be enabled (remove -B)")
	case buildcfg.GOOS != "linux" || buildcfg.GOARCH != "amd64":
		base.ErrorfAt(src.NoXPos, 0, "ownership: requires linux/amd64, got %s/%s", buildcfg.GOOS, buildcfg.GOARCH)
	case buildcfg.GOAMD64 < 1 || buildcfg.GOAMD64 > 4:
		base.ErrorfAt(src.NoXPos, 0, "ownership: requires GOAMD64 v1 through v4, got v%d", buildcfg.GOAMD64)
	case !base.Flag.Complete:
		base.ErrorfAt(src.NoXPos, 0, "ownership: requires complete Go sources (-complete) without external assembly or C code")
	case len(pkg.Embeds) != 0:
		for _, n := range pkg.Embeds {
			base.ErrorfAt(n.Pos(), 0, "ownership: //go:embed is unsupported for variable %s", n.Sym().Name)
		}
	case base.Flag.Cfg.Instrumenting:
		base.ErrorfAt(src.NoXPos, 0, "ownership: cannot instrument checked code with -race, -msan or -asan")
	case base.Flag.Cfg.CoverageInfo != nil:
		base.ErrorfAt(src.NoXPos, 0, "ownership: coverage instrumentation (-coveragecfg) is unsupported")
	case len(pkg.CgoPragmas) != 0:
		base.ErrorfAt(src.NoXPos, 0, "ownership: cgo directives are unsupported")
	}
}

// Check retained declarations after dependency selection. A blank unsafe
// import can accompany a //go:linkname variable. Diagnose the variable
// and its external storage before checking imports.
func checkPackageVariables(pkg *ir.Package, tables frozenTables) {
	for _, n := range pkg.Externs {
		if base.Ctxt.Pkgpath == "os" && (n.Sym().Name == "Args" || n.Sym().Name == "environ") {
			// The linker binds this exact header to the process entry.
			if n.Defn != nil || n.Embed != nil || !textTable(n) || !stringList(n.Type()) || n.Type().Sym() != nil {
				reject(n, "os."+n.Sym().Name+" must be an uninitialized []string")
			}
		}
		if n.Op() != ir.ONAME || n.Class != ir.PEXTERN {
			continue
		}
		if link := n.Sym().Linkname; link != "" {
			base.ErrorfAt(n.Pos(), 0, "ownership: cannot verify package variable %s linked to %s by //go:linkname", n.Sym().Name, link)
			continue
		}
		if packageValue(n) || packageText(n) || staticTextTable(n) || atomicGlobal(n) || syncCell(n) || emptyReceiver(n) || privateTable(n) || tables[n] != nil {
			continue
		}
		base.ErrorfAt(n.Pos(), 0, "ownership: cannot establish a lifetime for package variable %s of type %v", n.Sym().Name, n.Type())
	}
}

// checkPackageImports defers the runtime import check until worker exits
// are lowered. Only the syntax pass can admit a blank unsafe import, and
// only dropping private aliases can make it unnecessary here.
func checkPackageImports(pkg *ir.Package, droppedAliases bool) *types.Pkg {
	var runtimePkg *types.Pkg
	for _, dep := range pkg.Imports {
		switch dep.Path {
		case "runtime":
			runtimePkg = dep
		case "unsafe":
			if droppedAliases {
				continue
			}
			// Prefer the retained declaration to the blank import that
			// permits it. Linked variables were diagnosed above.
			for _, fn := range pkg.Funcs {
				if link := fn.Sym().Linkname; link != "" {
					base.ErrorfAt(fn.Pos(), 0, "ownership: cannot verify function %s linked to %s by //go:linkname", fn.Sym().Name, link)
				}
			}
			if base.Errors() != 0 {
				return nil
			}
			fallthrough
		case "internal/race":
			base.ErrorfAt(src.NoXPos, 0, "ownership: import of %q is unsupported", dep.Path)
			return nil
		}
	}
	return runtimePkg
}

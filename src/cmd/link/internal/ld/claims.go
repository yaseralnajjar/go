// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import "cmd/link/internal/sym"

// checkClaims checks that either the runtime and all packages count the claims on
// heap objects or none does. The code of a package that does not would leave
// pointers to objects that the others free. The flag -f skips the check, for code
// that calls the runtime itself.
func (ctxt *Link) checkClaims() {
	if *flagF {
		return
	}
	s := ctxt.loader.Lookup("runtime.ownstore", sym.SymVerABIInternal)
	counts := s != 0 && ctxt.loader.SymType(s).IsText()
	for _, lib := range ctxt.Library {
		switch {
		case len(lib.Units) == 0 || lib.Claims == counts:
			// The first is a package in a shared library.
		case counts:
			Exitf("package %s does not count the claims on heap objects, but the runtime relies on that; build all packages with -d=ownclaims=1", lib)
		default:
			Exitf("package %s counts the claims on heap objects, but the runtime does not; build with -tags=goownership.nogc,goownership.heap,goownership.claims", lib)
		}
	}
}

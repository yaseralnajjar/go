// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

import "cmd/compile/internal/types"

// IsOwnershipSliceMutator reports whether sym changes elements of a
// checked pointer slice without retaining its header or exposing capacity.
func IsOwnershipSliceMutator(sym *types.Sym) bool {
	return sym != nil && sym.Pkg == Pkgs.Runtime && (sym.Name == "ownershipDropPointers" || sym.Name == "ownershipReplacePointer")
}

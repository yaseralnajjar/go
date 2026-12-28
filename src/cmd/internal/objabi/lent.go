// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package objabi

import "strings"

// LentMark separates the name of a function from the list of loans in the symbol of
// its second form; see cmd/compile/internal/ssa/claimfacts.go.
const LentMark = "·lent"

// TrimLentMark returns the name of the function that has the symbol name. Tracebacks
// and debuggers show both forms of a function under this name.
func TrimLentMark(name string) string {
	name, _, _ = strings.Cut(name, LentMark)
	return name
}

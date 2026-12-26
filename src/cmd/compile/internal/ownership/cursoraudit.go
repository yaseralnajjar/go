// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/internal/src"
)

// Save the checked sites before escape analysis. The post-escape
// verifier must see each exactly once, with no intervening header
// replacements. Keep copies of the bounds, not just slice identities.
func (c *checker) recordCursors(pkg *ir.Package) {
	var cursors map[*ir.Name]ir.OwnershipCursor
	for as := range c.advances {
		x := as.X.(*ir.Name)
		if x.Class == ir.PPARAM && !view(x.Type()) {
			continue
		}
		if cursors == nil {
			cursors = make(map[*ir.Name]ir.OwnershipCursor)
		}
		cursor := cursors[x]
		if cursor.Steps == nil {
			cursor.Steps = make(map[*ir.AssignStmt]*ir.SliceExpr)
			cursor.Source = x
			if x.Class == ir.PAUTO {
				def := x.Defn.(*ir.AssignStmt)
				cursor.Def = def
				cursor.Source = cursorSource(x)
				cursor.Initial = def.Y
				cursor.Length = cursorLength(def.Y)
				if _, ok := def.Y.(*ir.SliceExpr); ok {
					cursor.Initial = ir.Copy(def.Y)
				}
			}
			cursors[x] = cursor
		}
		cursor.Steps[as] = ir.DeepCopy(src.NoXPos, as.Y).(*ir.SliceExpr)
	}
	if cursors != nil {
		if pkg.OwnershipCursors == nil {
			pkg.OwnershipCursors = make(map[*ir.Func]map[*ir.Name]ir.OwnershipCursor)
		}
		pkg.OwnershipCursors[c.fn] = cursors
	}
}

// Bind the initial interval to the original projection. A different
// lower or capacity bound can change overlap even at the same length.
func sameProjection(v ir.Node, old *ir.SliceExpr) bool {
	s, ok := v.(*ir.SliceExpr)
	return ok && old != nil && s.Op() == old.Op() && s.X == old.X &&
		s.Low == old.Low && s.High == old.High && s.Max == old.Max
}

func validCursorOrigin(x *ir.Name, c ir.OwnershipCursor) bool {
	if x.Class == ir.PPARAM {
		return c.Source == x && c.Def == nil && view(x.Type())
	}
	if x.Class != ir.PAUTO || c.Def == nil || x.Defn != c.Def || c.Source == nil || cursorSource(x) != c.Source || cursorLength(c.Def.Y) != c.Length {
		return false
	}
	if old, ok := c.Initial.(*ir.SliceExpr); ok {
		return sameProjection(c.Def.Y, old)
	}
	return c.Def.Y == c.Initial
}

func validCursorStep(x *ir.Name, as *ir.AssignStmt, old *ir.SliceExpr) bool {
	v, ok := as.Y.(*ir.SliceExpr)
	if !ok || old == nil || as.Def || as.X != x || len(as.Init()) != 0 || !v.Bounded() || v.Op() != old.Op() || old.X != x {
		return false
	}
	if clampCapacity(as, x) {
		return clipsToLength(old, x)
	}
	if keep := cursorPrefix(as, x); keep >= 0 {
		return slicePrefix(old) && bound(old.High, -1) == keep
	}
	if hi := variablePrefix(as, x); hi != nil {
		return slicePrefix(old) && old.High == hi
	}
	if i, j := intervalCut(v, x); i != nil {
		before, after := intervalCut(old, x)
		return before == i && after == j
	}
	if suffixWindow(v, x) && suffixWindow(old, x) {
		return (v.High == nil) == (old.High == nil) && ir.SameSafeExpr(v.Low, old.Low)
	}
	// Preserve the individual offsets. Equal total losses can point
	// at different elements of the same allocation.
	return trimStep(v, x) > 0 && trimStep(old, x) > 0 &&
		bound(v.Low, 0) == bound(old.Low, 0) && endOffset(v.High, x) == endOffset(old.High, x)
}

// Check writes, including range variables, tuple assignments and
// expression initializers. A capture would allow a hidden later write.
func verifyCursors(fn *ir.Func, cursors map[*ir.Name]ir.OwnershipCursor) bool {
	want := 0
	for x, c := range cursors {
		if x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || x.Esc() == ir.EscHeap ||
			!validCursorOrigin(x, c) || len(c.Steps) == 0 {
			return false
		}
		want += len(c.Steps)
		if c.Def != nil {
			want++
		}
	}
	seen := make(map[*ir.AssignStmt]bool, want)
	bad := anyWithHidden(fn, func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range cl.Func.ClosureVars {
				if _, ok := cursors[v.Canonical()]; ok {
					return true
				}
			}
		}
		return writesTarget(n, func(v ir.Node) bool {
			x, ok := v.(*ir.Name)
			if !ok {
				return false
			}
			cursor, ok := cursors[x]
			if !ok {
				return false
			}
			as, ok := n.(*ir.AssignStmt)
			if !ok || seen[as] || as != cursor.Def && !validCursorStep(x, as, cursor.Steps[as]) {
				return true
			}
			seen[as] = true
			return false
		})
	})
	return !bad && len(seen) == want
}

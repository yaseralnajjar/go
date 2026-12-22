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
		if x.Class != ir.PAUTO {
			continue
		}
		if cursors == nil {
			cursors = make(map[*ir.Name]ir.OwnershipCursor)
		}
		cursor := cursors[x]
		if cursor.Def == nil {
			def := x.Defn.(*ir.AssignStmt)
			cursor = ir.OwnershipCursor{
				Def:     def,
				Source:  cursorSource(x),
				Initial: def.Y,
				Length:  cursorLength(def.Y),
				Steps:   make(map[*ir.AssignStmt]*ir.SliceExpr),
			}
			if _, ok := def.Y.(*ir.SliceExpr); ok {
				cursor.Initial = ir.Copy(def.Y)
			}
			cursors[x] = cursor
		}
		step := ir.Copy(as.Y).(*ir.SliceExpr)
		step.Low = ir.DeepCopy(src.NoXPos, step.Low)
		cursor.Steps[as] = step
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
	if c.Def == nil || x.Defn != c.Def || c.Source == nil || cursorSource(x) != c.Source || cursorLength(c.Def.Y) != c.Length {
		return false
	}
	if old, ok := c.Initial.(*ir.SliceExpr); ok {
		return sameProjection(c.Def.Y, old)
	}
	return c.Def.Y == c.Initial
}

func validCursorStep(x *ir.Name, as *ir.AssignStmt, old *ir.SliceExpr) bool {
	v, ok := as.Y.(*ir.SliceExpr)
	return ok && old != nil && !as.Def && as.X == x && len(as.Init()) == 0 && v.Bounded() &&
		v.Op() == old.Op() && v.High == old.High && v.Max == old.Max && suffixWindow(v, x) &&
		ir.SameSafeExpr(v.Low, old.Low)
}

// Check writes, including range variables, tuple assignments and
// expression initializers. A capture would allow a hidden later write.
func verifyCursors(fn *ir.Func, cursors map[*ir.Name]ir.OwnershipCursor) bool {
	want := 0
	for x, c := range cursors {
		if x.Curfn != fn || x.Class != ir.PAUTO || x.IsClosureVar() || x.Addrtaken() || x.Esc() == ir.EscHeap ||
			!validCursorOrigin(x, c) || len(c.Steps) == 0 {
			return false
		}
		want += 1 + len(c.Steps)
	}
	seen := make(map[*ir.AssignStmt]bool, want)
	bad := ir.Any(fn, func(n ir.Node) bool {
		if cl, ok := n.(*ir.ClosureExpr); ok {
			for _, v := range cl.Func.ClosureVars {
				if cursors[v.Canonical()].Def != nil {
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

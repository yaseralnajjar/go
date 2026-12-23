// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// Each point receives the weakest minimum length from all predecessors.
// A prefix keeps its specified length. Advancing consumes that many
// elements from the front. A read requires the given length on every
// path, but leaves the header unchanged.
type sliceLengths struct {
	origin   *ir.AssignStmt // start of a fresh local lifetime, if any
	initial  int64          // known minimum at the declaration
	cuts     map[*flowPoint]ir.Node
	advances map[*flowPoint]int64
	reads    map[*flowPoint]int64
	after    map[*flowPoint]int64 // minimum established on normal completion
}

func (proof sliceLengths) minimum(f *forwardFlow, entry *flowPoint, s *ir.Name) map[*flowPoint]int64 {
	cuts, advances := proof.cuts, proof.advances
	lower := map[*flowPoint]int64{entry: 0}
	// A checked prefix keeps the original base and capacity. Retain
	// the largest prefix known to have been visible since that base
	// was established. Only a reslice may use this second bound.
	var retained map[*flowPoint]int64
	if advances != nil {
		retained = make(map[*flowPoint]int64)
	}
	work := []*flowPoint{entry}
	for len(work) != 0 {
		p := work[len(work)-1]
		work = work[:len(work)-1]
		length := lower[p]
		span := retained[p]
		if proof.reads[p] > length {
			return nil
		}
		if advances[p] != 0 {
			// A suffix can change the base or clip the capacity. Preserve
			// the earlier extent only for an exact two-index prefix.
			if as, ok := f.stmt[p].(*ir.AssignStmt); !ok || !selfPrefix(as, s) {
				span = 0
			}
		}
		if step := advances[p]; step == variableAdvance {
			length = 0
		} else if step > 0 {
			if step > length {
				return nil
			}
			length -= step
		}
		if borrowRuntimeCall(f.stmt[p]) == "ownershipSwapPointers" {
			args := f.stmt[p].(*ir.CallExpr).Args
			if len(args) != 3 {
				return nil
			}
			if args[0] == s {
				for _, x := range args[1:] {
					if i := bound(x, -1); len(x.Init()) != 0 || !(i >= 0 && i < length || fromEnd(x, s, length)) {
						return nil
					}
				}
			}
		}
		if split := cuts[p]; split != nil {
			if keep := bound(split, -1); keep >= 0 && keep <= length {
				length = keep
			} else if fromEnd(split, s, length) {
				length -= bound(split.(*ir.BinaryExpr).Y, -1)
			} else {
				return nil
			}
		}
		switch n := f.stmt[p].(type) {
		case *ir.AssignStmt:
			if n.X == s {
				if n == proof.origin {
					span = 0
					length = proof.initial
					if mk, ok := n.Y.(*ir.MakeExpr); ok && mk.Op() == ir.OMAKESLICE {
						length = max(0, bound(mk.Len, 0))
					}
				} else if advances != nil {
					if clampCapacity(n, s) {
						span = 0
					} else if advances[p] == 0 {
						keep := cursorPrefix(n, s)
						if keep < 0 || keep > max(length, span) {
							return nil
						}
						length = keep
					}
				} else if emptyPointerSlice(n, s) {
					length = 0
				} else if call, ok := n.Y.(*ir.CallExpr); ok && call.Op() == ir.OAPPEND && !call.IsDDD && len(call.Args) > 1 {
					length = min(maxOwnedBytes, length+int64(len(call.Args)-1))
				}
			}
		case *ir.ForStmt, *ir.RangeStmt:
			if ir.Any(n, func(x ir.Node) bool { return prefixTarget(x) == s }) {
				length = 0
			}
		}
		length = max(length, proof.after[p])
		var yes, no int64
		if cmp, _ := f.predicate[p].(*ir.BinaryExpr); cmp != nil && len(f.next[p]) == 2 {
			if x, onTrue, onFalse := lengthBounds(cmp); x == s {
				yes, no = onTrue, onFalse
			} else if advances != nil && s.Type().IsString() {
				yes, no = f.savedLengthBounds(entry, p, cmp, s)
			}
		}
		for i, next := range f.next[p] {
			out := length
			if i == 0 {
				out = max(out, yes)
			} else {
				out = max(out, no)
			}
			old, seen := lower[next]
			limit := max(out, span)
			if seen {
				out = min(old, out)
				limit = min(retained[next], limit)
			}
			if !seen || out < old || retained != nil && limit < retained[next] {
				lower[next] = out
				if retained != nil {
					retained[next] = limit
				}
				work = append(work, next)
			}
		}
	}
	return lower
}

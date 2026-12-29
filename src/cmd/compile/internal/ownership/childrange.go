// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"math"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A loop covers a half-open interval of static launch sites. An
// iteration reserves all its sites, even on paths that skip a launch.
type childRange struct {
	loop       ir.Node
	first, end int
}

type childStep struct {
	key    *ir.Name
	stride int64
}

type childIndex struct {
	base   int64       // ordinal with all enclosing indices zero
	repeat int64       // maximum executions of this site
	steps  []childStep // innermost first
}

func (p childLaunch) index(i int) childIndex {
	if p.indices == nil {
		return childIndex{base: int64(i) + 1, repeat: 1}
	}
	return p.indices[i]
}

// A counted launch interval reserves the full bound, even if a branch
// or a short range leaves some ordinals unused.
func childLimit(r *ir.RangeStmt) int64 {
	if count := workerIterations(r); count >= 0 {
		return count
	}
	if n := workerTrips(r); n != nil {
		return workerCeiling(n, math.MaxInt64)
	}
	return -1
}

// Close inner intervals first. At the end of a loop its first trip
// already includes the full width of all nested loops. Reserve the
// remaining trips without unrolling the body or allocating captures.
// The maximum ordinal and every intermediate fit in a worker ID.
func childIndices(n int, loops []childRange) ([]childIndex, bool) {
	if len(loops) == 0 {
		return nil, true
	}
	indices := make([]childIndex, n)
	var total int64
	for i := range indices {
		total++
		indices[i] = childIndex{base: total, repeat: 1}
		for len(loops) > 0 && loops[0].end == i+1 {
			span := loops[0]
			loops = loops[1:]
			r, ok := span.loop.(*ir.RangeStmt)
			if !ok || r == nil || span.first < 0 || span.first > i {
				return nil, false
			}
			key, ok := r.Key.(*ir.Name)
			if !ok || r.X == nil || key == nil || key.Type() == nil || key.Class != ir.PAUTO || key.IsClosureVar() || key.Addrtaken() || !key.Type().IsInteger() ||
				!key.AutoTemp() && (!r.Def || key.Defn != r) || key == r.Value || writesIndices(r.Body, key, nil) {
				return nil, false
			}
			count := childLimit(r)
			if count < 0 || count >= ownershipabi.MaxWorkerID {
				return nil, false
			}
			if count <= 1 {
				continue
			}
			stride := total - indices[span.first].base + 1
			total += (count - 1) * stride
			if total >= ownershipabi.MaxWorkerID {
				return nil, false
			}
			for j := span.first; j <= i; j++ {
				idx := &indices[j]
				idx.repeat *= count
				idx.steps = append(idx.steps, childStep{key, stride})
			}
		}
	}
	return indices, len(loops) == 0 && total < ownershipabi.MaxWorkerID
}

func (i childIndex) equal(other childIndex) bool {
	return i.base == other.base && i.repeat == other.repeat && slices.Equal(i.steps, other.steps)
}

func (i childIndex) ordinal(pos src.XPos) ir.Node {
	v := ir.NewInt(pos, i.base)
	for _, step := range i.steps {
		term := typecheck.Conv(step.key, types.Types[types.TINT])
		if step.stride > 1 {
			term = ir.NewBinaryExpr(pos, ir.OMUL, term, ir.NewInt(pos, step.stride))
		}
		v = ir.NewBinaryExpr(pos, ir.OADD, v, term)
	}
	return v
}

// Match the arithmetic in the lowered guard, including every key and
// conversion. An initializer could change an index before it is read.
func (i childIndex) matches(v ir.Node) bool {
	for _, step := range slices.Backward(i.steps) {
		add, ok := v.(*ir.BinaryExpr)
		if !ok || add.Op() != ir.OADD || len(add.Init()) != 0 || add.Type() != types.Types[types.TINT] {
			return false
		}
		v = add.X
		term := add.Y
		if step.stride > 1 {
			mul, ok := term.(*ir.BinaryExpr)
			if !ok || mul.Op() != ir.OMUL || len(mul.Init()) != 0 || mul.Type() != types.Types[types.TINT] || mul.Y == nil || mul.Y.Type() != types.Types[types.TINT] || len(mul.Y.Init()) != 0 || bound(mul.Y, -1) != step.stride {
				return false
			}
			term = mul.X
		}
		if term == nil || term.Type() != types.Types[types.TINT] || len(term.Init()) != 0 {
			return false
		}
		if conv, ok := term.(*ir.ConvExpr); ok && (conv.Op() == ir.OCONV || conv.Op() == ir.OCONVNOP) {
			term = conv.X
		}
		if term != step.key {
			return false
		}
	}
	return v != nil && v.Type() == types.Types[types.TINT] && len(v.Init()) == 0 && i.base >= 0 && bound(v, -1) == i.base
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// For a search of an immutable string, certify the byte at each
// nonnegative result. The length proof has already checked every
// change to the cursor. Only a suffix can replace the input, so
// original length minus current length is the offset of its first byte.
func (p *lengthLimitProof) matchByte(fn *ir.Func, returns []*ir.ReturnStmt) int {
	if !p.stable && (p.snapshot == nil || p.snapshot.Addrtaken() || p.minimum == nil) {
		return 0
	}
	matches := make(map[*ir.ReturnStmt]ir.Node)
	ir.Visit(fn, func(n ir.Node) {
		branch, ok := n.(*ir.IfStmt)
		if !ok || len(branch.Body) != 1 {
			return
		}
		ret, ok := branch.Body[0].(*ir.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return
		}
		cmp, ok := branch.Cond.(*ir.BinaryExpr)
		if !ok || cmp.Op() != ir.OEQ || len(cmp.Init()) != 0 {
			return
		}
		at, ok := cmp.X.(*ir.IndexExpr)
		if !ok || at.Op() != ir.OINDEX || len(at.Init()) != 0 || at.X != p.input || len(at.Index.Init()) != 0 || !integerLiteral(at.Index, 0) {
			return
		}
		v := ret.Results[0]
		if len(v.Init()) != 0 {
			return
		}
		if p.stable && integerLiteral(v, 0) {
			matches[ret] = cmp.Y
		} else if sub, ok := v.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && sub.X == p.snapshot && currentLength(sub.Y, p.input) {
			matches[ret] = cmp.Y
		}
	})
	var byteParam *ir.Name
	for _, ret := range returns {
		if len(ret.Results) != 1 {
			return 0
		}
		v := ret.Results[0]
		if len(v.Init()) != 0 {
			return 0
		}
		if ir.IsConst(v, constant.Int) && ir.Int64Val(v) < 0 {
			continue
		}
		witness := matches[ret]
		if call, ok := v.(*ir.CallExpr); ok && p.stable {
			arg, b := lengthArgument(call, p.pkg, 0)
			if b != nil && b.MatchByte != 0 && arg == p.input && call.Args[b.Param] == arg {
				witness = call.Args[b.MatchByte-1]
			}
		}
		x, ok := witness.(*ir.Name)
		if !ok || x.Class != ir.PPARAM || x.Curfn != fn || !types.Identical(x.Type(), types.ByteType) || x.Addrtaken() || byteParam != nil && x != byteParam {
			return 0
		}
		byteParam = x
	}
	if byteParam != nil && !ir.Reassigned(byteParam) {
		for i, field := range fn.Type().Params() {
			if field.Nname == byteParam {
				return i + 1
			}
		}
	}
	return 0
}

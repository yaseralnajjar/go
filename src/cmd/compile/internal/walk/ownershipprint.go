// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package walk

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// walkPrint has evaluated all operands. Only synchronous writes belong
// inside the lock. No checked code can suspend or panic while holding it.
func walkOwnershipPrint(n *ir.CallExpr, init *ir.Nodes) ir.Node {
	pos := n.Pos()
	calls := ir.Nodes{mkcall("ownershipPrintLock", nil, init)}
	args := n.Args
	for i, arg := range args {
		// Fuse a final newline with a numeric write.
		line := i == len(args)-2 && ir.IsConst(args[i+1], constant.String) && ir.StringVal(args[i+1]) == "\n" && !arg.Type().IsString()
		switch t := arg.Type(); {
		case t.IsString():
			calls.Append(mkcall("ownershipWrite", nil, init, typecheck.Conv(arg, types.Types[types.TSTRING])))
		case t.IsBoolean():
			calls.Append(mkcall("ownershipWriteBool", nil, init, typecheck.Conv(arg, types.Types[types.TBOOL]), ir.NewBool(pos, line)))
		case t.IsInteger():
			calls.Append(mkcall("ownershipWriteInt", nil, init, typecheck.Conv(arg, types.Types[types.TUINT64]), ir.NewBool(pos, t.IsSigned()), ir.NewBool(pos, line)))
		default:
			base.FatalfAt(arg.Pos(), "unexpected checked print operand %v", t)
		}
		if line {
			break
		}
	}
	calls.Append(mkcall("ownershipPrintUnlock", nil, init))
	return walkStmt(typecheck.Stmt(ir.NewBlockStmt(pos, calls)))
}

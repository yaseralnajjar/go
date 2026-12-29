// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"go/constant"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/compile/internal/walk"
)

// Lower puts fns, the functions of the package being compiled, in the order
// of evaluation and analyzes them. It has to run after escape analysis, and
// before the first of them is walked. What callers in other packages have to
// know goes into the export data, see export. With -d=lifetime it also prints
// a report. With -d=lowerlifetime=2 it then makes them release storage. Such
// a package can only be linked with a runtime that has ownrelease. Functions
// that the compiler makes later are neither ordered here nor analyzed, and
// release nothing.
//
// The order is that of package walk, which the rest of the compiler follows.
// Its owner mode sees to it that between two statements only variables,
// including its temporaries, are responsible for storage.
func Lower(fns []*ir.Func) {
	order(fns)
	p := analyze(fns)
	p.export()
	if base.Debug.Lifetime != 0 {
		p.report()
	}
	if base.ReleaseLifetime() {
		p.lower()
	}
}

func order(fns []*ir.Func) {
	for _, fn := range fns {
		if ir.FuncName(fn) == "_" {
			continue // the compiler skips it
		}
		walk.Order(fn)
	}
	// The functions with errors are only partly ordered. The compiler would
	// not notice these errors, either, and compile what Walk leaves alone.
	base.ExitIfErrors()
}

// inFrame reports whether the storage that n creates is always in the frame.
// Escape analysis allows that for more operations, but some of these use the
// heap if they need more room than the frame has for them.
func inFrame(n ir.Node) bool {
	if x, ok := n.(*ir.Name); ok {
		return x.Esc() != ir.EscHeap
	}
	if n.Esc() != ir.EscNone {
		return false
	}
	switch n.Op() {
	case ir.ONEW, ir.OPTRLIT, ir.OSLICELIT, ir.OCLOSURE, ir.OMETHVALUE, ir.ORUNESTR:
		return true
	case ir.OMAKESLICE:
		n := n.(*ir.MakeExpr)
		size := n.Cap
		if size == nil {
			size = n.Len
		}
		return ir.IsSmallIntConst(size)
	case ir.OSTR2BYTES:
		x := n.(*ir.ConvExpr).X
		return ir.IsConst(x, constant.String) && int64(len(ir.StringVal(x))) <= ir.MaxImplicitStackVarSize
	case ir.OCONVIFACE:
		return !walk.DataWordAllocates(n.(*ir.ConvExpr))
	}
	return false
}

// notMade returns an operand of n that creates no storage in spite of its
// form, because package walk recognizes n as a whole. If there is none it
// returns nil.
func notMade(n ir.Node) ir.Node {
	switch n.Op() {
	case ir.OAPPEND:
		if n := n.(*ir.CallExpr); n.IsDDD && n.Args[1].Op() == ir.OMAKESLICE {
			return n.Args[1]
		}
	case ir.OLEN:
		if x := n.(*ir.UnaryExpr).X; x.Op() == ir.OBYTES2STR || x.Op() == ir.OSTR2RUNES {
			return x
		}
	case ir.OSTR2BYTES:
		if x := n.(*ir.ConvExpr).X; x.Op() == ir.OADDSTR {
			return x
		}
	}
	return nil
}

// isStatic reports whether n is read-only data that order has made for a
// constant or literal. It refers only to other such data.
func isStatic(n ir.Node) bool {
	switch n := n.(type) {
	case *ir.Name:
		return n.Class == ir.PEXTERN && n.Readonly()
	case *ir.LinksymOffsetExpr:
		return n.Linksym == ir.Syms.ZeroVal
	}
	return false
}

// throughPointer returns x if n is *(*T)(&x). In this way order changes the
// type of a map key.
func throughPointer(n *ir.StarExpr) *ir.Name {
	if conv, ok := n.X.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVNOP {
		if addr, ok := conv.X.(*ir.AddrExpr); ok && addr.Op() == ir.OADDR && ir.IsAutoTmp(addr.X) {
			return addr.X.(*ir.Name)
		}
	}
	return nil
}

// isText reports whether n is a constant string that is not empty.
func isText(n ir.Node) bool { return n.Op() == ir.OLITERAL && ir.StringVal(n) != "" }

// isByte reports whether a value of type t is a single byte. The runtime has
// all of these, so that an interface can refer to them.
func isByte(t *types.Type) bool {
	c := t.SoleComponent()
	return t.Size() == 1 && c != nil && (c.IsInteger() || c.IsBoolean())
}

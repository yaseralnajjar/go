// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// Bound the scratch array by the same 128-byte limit as a copied
// aggregate. Width counts elements, not bytes.
const maxAppendWidth = 128

func appendSignature(fn *ir.Func, lowered bool) bool {
	sig := fn.Type()
	if fn.Sym().Linkname != "" || sig.HasShape() || sig.IsVariadic() || sig.NumParams() == 0 || sig.NumResults() != 1 || sig.Result(0).Sym != nil {
		return false
	}
	// A value receiver cannot alias the destination or the scratch
	// buffer. Check its argument at the call like any other method.
	if r := sig.Recv(); r != nil && (!plain(r.Type) || r.Type.Sym() == nil || r.Type.IsFullyInstantiated() || fn.Wrapper() || fn.ABIWrapper()) {
		return false
	}
	first := sig.Param(0)
	if !borrowFormal(first) || !view(first.Type) || !scalar(first.Type.Elem()) {
		return false
	}
	for _, f := range sig.Params()[1:] {
		if !scalar(f.Type) {
			return false
		}
	}
	if lowered {
		return sig.Result(0).Type == types.Types[types.TINT]
	}
	return types.Identical(first.Type, sig.Result(0).Type)
}

func validAppendWriter(fn *ir.Func, fact ir.OwnershipSummary, lowered bool) bool {
	if !appendSignature(fn, lowered) || fact.MinLength == 0 || fact.Result != 0 || fact.Unwinds || fact.WordOrder != 0 ||
		fact.IntRange != nil && !validIntRange(fn.Type(), fact.IntRange) {
		return false
	}
	for _, bits := range fact.ReadOnly {
		if bits != 0 {
			return false
		}
	}
	return fact.MinLength <= maxAppendWidth/uint64(fn.Type().Param(0).Type.Elem().Size())
}

// For a function of the form
//
//	func put(b []byte, v int) []byte { return append(b, byte(v)) }
//
// keep allocation, growth and cleanup in the caller. Pass a fresh
// short array to put and receive the number of elements written.
// The input header is invisible to this function on every path.
func lowerAppendWriters(pkg *ir.Package, encoded map[*ir.Name]bool) {
	writers := make(map[*ir.Func]uint64)
	for fn, fact := range pkg.OwnershipSummaries {
		if fact.AppendWriter {
			writers[fn] = fact.MinLength
		}
	}
	tails := make(map[*ir.CallExpr]bool)
	ir.VisitFuncsBottomUp(pkg.Funcs, func(group []*ir.Func, recursive bool) {
		if recursive {
			return
		}
		for _, fn := range group {
			if !concreteDeclaration(fn) || fn.Pragma&^ir.Noinline != 0 || !appendSignature(fn, false) {
				continue
			}
			width, returns := appendWidth(fn, writers)
			if width == 0 {
				continue
			}
			writers[fn] = width
			saveSummary(pkg, fn, ir.OwnershipSummary{AppendWriter: true, MinLength: width})
			ir.WithFunc(fn, func() {
				for _, ret := range returns {
					call := ret.Results[0].(*ir.CallExpr)
					if call.Op() != ir.OAPPEND {
						tails[call] = true
						continue
					}
					if call.IsDDD {
						// The scratch slice covers the entire source. The
						// result of copy is exactly the initialized length.
						ret.Results[0] = typecheck.Expr(ir.NewBinaryExpr(call.Pos(), ir.OCOPY, call.Args[0], call.Args[1]))
						continue
					}
					// Scratch cannot alias a scalar argument. Emit stores in
					// argument order, before the return's own cleanup.
					args := call.Args[1:]
					for i, arg := range args {
						dst := ir.NewIndexExpr(call.Pos(), call.Args[0], ir.NewInt(call.Pos(), int64(i)))
						ret.PtrInit().Append(typecheck.Stmt(ir.NewAssignStmt(call.Pos(), dst, arg)))
					}
					ret.Results[0] = ir.NewBasicLit(call.Pos(), types.Types[types.TINT], constant.MakeInt64(int64(len(args))))
				}
			})
		}
	})
	if len(writers) == 0 {
		return
	}
	for fn := range writers {
		replaceResults(fn, 1, types.TINT)
	}
	for call := range tails {
		setWriterResult(call)
	}
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			var edit func(ir.Node) ir.Node
			edit = func(n ir.Node) ir.Node {
				if dst, call := appendAssignment(fn, n); call != nil {
					if width := writers[writerTarget(call.Fun)]; width != 0 {
						encoded[dst] = true
						tails[call] = true
						return appendOutput(fn, dst, call, width)
					}
				}
				ir.EditChildrenWithHidden(n, edit)
				return n
			}
			for i, n := range fn.Body {
				fn.Body[i] = edit(n)
			}
		})
	}
	// No function value, deferred call or hidden argument may retain
	// a reference expecting the original slice result convention.
	var visit func(ir.Node, ir.Node) bool
	visit = func(n, parent ir.Node) bool {
		if writers[writerTarget(n)] != 0 {
			call, ok := parent.(*ir.CallExpr)
			if !ok || !tails[call] || call.Fun != n {
				reject(parent, "append helper requires a direct assignment to its first argument")
			}
		}
		return ir.DoChildrenWithHidden(n, func(child ir.Node) bool { return visit(child, n) })
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			visit(stmt, fn)
		}
	}
}

// writerTarget recognizes both a function and a direct method. Include
// stored method values in the final use audit, even though they cannot
// be lowered to verified calls.
func writerTarget(n ir.Node) *ir.Func {
	switch x := n.(type) {
	case *ir.Name:
		if x.Class == ir.PFUNC {
			return x.Func
		}
	case *ir.SelectorExpr:
		if x.Selection != nil && (x.Op() == ir.OMETHEXPR || x.Op() == ir.OMETHVALUE || x.Op() == ir.ODOTMETH) {
			if name := ir.MethodExprName(x); name != nil {
				return name.Func
			}
		}
	}
	return nil
}

// A method expression includes the receiver before its first
// parameter. The receiver must still evaluate in its original position.
func writerBuffer(call *ir.CallExpr) int {
	if call.Op() == ir.OAPPEND {
		return 0
	}
	target := writerTarget(call.Fun)
	if target == nil || call.Op() != ir.OCALLFUNC || len(call.Args) != len(target.Type().RecvParams()) {
		return -1
	}
	if r := target.Type().Recv(); r != nil {
		sel, ok := call.Fun.(*ir.SelectorExpr)
		if !ok || sel.Op() != ir.OMETHEXPR || len(sel.Init()) != 0 || !types.IdenticalStrict(sel.X.Type(), r.Type) {
			return -1
		}
	}
	return target.Type().NumRecvs()
}

func setWriterResult(call *ir.CallExpr) {
	if sel, ok := call.Fun.(*ir.SelectorExpr); ok {
		sel.SetType(types.NewSignature(nil, sel.Type().Params(), writerTarget(sel).Type().Results()))
	}
	call.SetType(types.Types[types.TINT])
}

func appendAssignment(fn *ir.Func, n ir.Node) (*ir.Name, *ir.CallExpr) {
	as, ok := n.(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 {
		return nil, nil
	}
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || call.GoDefer || len(call.Init()) != 0 || len(call.Args) == 0 {
		return nil, nil
	}
	i := writerBuffer(call)
	dst, ok := as.X.(*ir.Name)
	if !ok || dst.Class != ir.PAUTO || dst.Curfn != fn || dst.IsClosureVar() || i < 0 || i >= len(call.Args) || call.Args[i] != dst {
		return nil, nil
	}
	return dst, call
}

// All uses of p must be the first operand of a returned append or a
// forwarded writer. In particular no argument or branch can read p.
func appendWidth(fn *ir.Func, writers map[*ir.Func]uint64) (uint64, []*ir.ReturnStmt) {
	p, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || p.Addrtaken() || p.IsClosureVar() {
		return 0, nil
	}
	var returns []*ir.ReturnStmt
	var width uint64
	var invalid func(ir.Node) bool
	invalid = func(n ir.Node) bool {
		if n == p || n.Op() == ir.ODEFER || n.Op() == ir.OGO || n.Op() == ir.OCLOSURE {
			return true
		}
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return ir.DoChildrenWithHidden(n, invalid)
		}
		if len(ret.Results) != 1 || len(ret.Init()) != 0 {
			return true
		}
		call, ok := ret.Results[0].(*ir.CallExpr)
		if !ok {
			return true
		}
		i := writerBuffer(call)
		if i < 0 || i >= len(call.Args) || call.Args[i] != p || call.GoDefer ||
			len(call.Init()) != 0 || len(call.KeepAlive) != 0 {
			return true
		}
		if call.RType != nil {
			// A nongeneric append carries a static type descriptor.
			addr, ok := call.RType.(*ir.AddrExpr)
			if !ok || call.Op() != ir.OAPPEND || addr.Op() != ir.OADDR || len(addr.Init()) != 0 {
				return true
			}
			if _, ok := addr.X.(*ir.LinksymOffsetExpr); !ok || len(addr.X.Init()) != 0 {
				return true
			}
		}
		count := writers[writerTarget(call.Fun)]
		if call.IsDDD {
			if call.Op() != ir.OAPPEND || len(call.Args) != 2 {
				return true
			}
			count = appendSourceWidth(p, call.Args[1])
		} else if call.Op() == ir.OAPPEND {
			count = uint64(len(call.Args) - 1)
		}
		if count == 0 || count > maxAppendWidth/uint64(p.Type().Elem().Size()) {
			return true
		}
		for j, v := range call.Args {
			if i == j {
				continue
			}
			// Splitting the append into stores must not move a read
			// past a call or a channel receive in a later operand.
			if invalid(v) || call.Op() == ir.OAPPEND && ir.Any(v, func(x ir.Node) bool {
				_, call := x.(*ir.CallExpr)
				return call || x.Op() == ir.ORECV || len(x.Init()) != 0
			}) {
				return true
			}
		}
		width = max(width, count)
		returns = append(returns, ret)
		return false
	}
	for _, stmt := range fn.Body {
		if invalid(stmt) {
			return 0, nil
		}
	}
	return width, returns
}

// appendSourceWidth bounds the initialized prefix of a bulk append.
// No argument may share storage with the scratch parameter. A suffix
// or prefix of an immutable stack header cannot exceed its capacity.
// The ordinary slice checker proves the bounds.
func appendSourceWidth(p *ir.Name, src ir.Node) uint64 {
	if len(src.Init()) != 0 {
		return 0
	}
	if ir.IsConst(src, constant.String) && types.Identical(p.Type().Elem(), types.ByteType) {
		return max(1, uint64(len(ir.StringVal(src))))
	}
	if v, ok := src.(*ir.SliceExpr); ok && v.Op() == ir.OSLICE && v.Max == nil {
		src = v.X
	}
	x, ok := src.(*ir.Name)
	if !ok || x.Curfn != p.Curfn || !x.Type().IsSlice() || !types.Identical(x.Type().Elem(), p.Type().Elem()) {
		return 0
	}
	as := stackSliceDef(x)
	if as == nil {
		return 0
	}
	switch v := as.Y.(type) {
	case *ir.MakeExpr:
		return max(1, uint64(bound(v.Cap, bound(v.Len, -1))))
	case *ir.CompLitExpr:
		return max(1, uint64(v.Len))
	}
	return 0
}

func appendOutput(fn *ir.Func, dst *ir.Name, call *ir.CallExpr, width uint64) ir.Node {
	pos := call.Pos()
	init := ir.NewAssignStmt(pos, nil, nil)
	buf := bindOwnerSlot(fn, init, types.NewArray(dst.Type().Elem(), int64(width)))
	call.Args[writerBuffer(call)] = typecheck.Expr(ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, nil, nil))
	setWriterResult(call)
	as := ir.NewAssignStmt(pos, nil, call)
	n := bindOwnerSlot(fn, as, types.Types[types.TINT])
	// For short outputs, keep ordinary append's inline capacity check
	// and stores. Each arm reads exactly the initialized prefix after
	// the call. Limit expansion since the number of operands across
	// all arms grows quadratically with the width.
	if width <= 4 {
		var arms ir.Nodes
		for count := int64(1); count <= int64(width); count++ {
			args := ir.Nodes{dst}
			for i := range count {
				args = append(args, ir.NewIndexExpr(pos, buf, ir.NewInt(pos, i)))
			}
			grow := ir.NewCallExpr(pos, ir.OAPPEND, nil, args)
			update := ir.NewAssignStmt(pos, dst, grow)
			cond := ir.NewBinaryExpr(pos, ir.OEQ, n, ir.NewInt(pos, count))
			arms = ir.Nodes{ir.NewIfStmt(pos, cond, ir.Nodes{update}, arms)}
		}
		return typecheck.Stmt(ir.NewBlockStmt(pos, append(ir.Nodes{init, as}, arms...)))
	}
	positive := ir.NewBinaryExpr(pos, ir.OGT, n, ir.NewInt(pos, 0))
	fits := ir.NewBinaryExpr(pos, ir.OLE, n, ir.NewInt(pos, int64(width)))
	valid := ir.NewLogicalExpr(pos, ir.OANDAND, positive, fits)
	src := ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, n, nil)
	grow := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{dst, src})
	grow.IsDDD = true
	update := ir.NewAssignStmt(pos, dst, grow)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{init, as, ir.NewIfStmt(pos, valid, ir.Nodes{update}, nil)}))
}

// verifyAppendReturns rechecks the count published to a caller after
// lowering. Each return must either forward a checked count or initialize
// exactly the prefix it claims, with no gaps or duplicate destinations.
func verifyAppendReturns(pkg *ir.Package, fn *ir.Func) {
	fact := pkg.OwnershipSummaries[fn]
	if !fact.AppendWriter {
		return
	}
	p := fn.Type().Param(0).Nname.(*ir.Name)
	ir.VisitList(fn.Body, func(n ir.Node) {
		if ret, ok := n.(*ir.ReturnStmt); ok && !validAppendReturn(pkg, p, fact.MinLength, ret) {
			reject(ret, "append helper did not initialize the returned prefix")
		}
	})
}

func validAppendReturn(pkg *ir.Package, p *ir.Name, width uint64, ret *ir.ReturnStmt) bool {
	if len(ret.Results) != 1 {
		return false
	}
	result := ret.Results[0]
	if call, ok := result.(*ir.CallExpr); ok && call.Op() == ir.OCALLFUNC {
		i := writerBuffer(call)
		if i < 0 || i >= len(call.Args) {
			return false
		}
		fn := writerTarget(call.Fun)
		fact := pkg.OwnershipSummaries[fn]
		return fact.AppendWriter && validAppendWriter(fn, fact, true) && fact.MinLength <= width &&
			call.Type() == types.Types[types.TINT] && call.Args[i] == p && types.Identical(p.Type(), fn.Type().Param(0).Type) &&
			!call.IsDDD && !call.GoDefer && call.RType == nil && len(call.KeepAlive) == 0 &&
			len(ret.Init()) == 0 && len(call.Init()) == 0
	}
	if cp, ok := result.(*ir.BinaryExpr); ok && cp.Op() == ir.OCOPY {
		n := appendSourceWidth(p, cp.Y)
		return n > 0 && n <= width && cp.X == p && len(cp.Init()) == 0 && len(ret.Init()) == 0 && cp.Type() == types.Types[types.TINT]
	}
	count := bound(result, -1)
	if count <= 0 || uint64(count) > width || int64(len(ret.Init())) != count || len(result.Init()) != 0 {
		return false
	}
	for i, n := range ret.Init() {
		as, ok := n.(*ir.AssignStmt)
		if !ok || as.Def || as.Y == nil || len(as.Init()) != 0 {
			return false
		}
		dst, ok := as.X.(*ir.IndexExpr)
		if !ok || dst.Op() != ir.OINDEX || dst.X != p || len(dst.Init()) != 0 || len(dst.Index.Init()) != 0 || bound(dst.Index, -1) != int64(i) {
			return false
		}
	}
	return true
}

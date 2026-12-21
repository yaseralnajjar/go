// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"encoding/binary"
	"go/constant"
	"math"
	"slices"
	"strconv"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Linux reserves -1 through -4095 for errors. Keep the message and
// identity in static storage, including for errors unknown to Go.
// A two-byte tag cannot equal a qualified sentinel name or a fresh
// error tag. The offsets and tags are little-endian uint16 values.
const maxErrno = 4095

func errnoTag(n int) string {
	return string(binary.LittleEndian.AppendUint16(nil, uint16(n)))
}

func packErrnos(names map[int]string) string {
	data := make([]byte, 2*(maxErrno+1))
	for n := 1; n <= maxErrno; n++ {
		binary.LittleEndian.PutUint16(data[2*(n-1):], uint16(len(data)))
		data = binary.LittleEndian.AppendUint16(data, uint16(n))
		if s := names[n]; s != "" {
			data = append(data, s...)
		} else {
			data = append(data, "errno "...)
			data = strconv.AppendInt(data, int64(n), 10)
		}
		if len(data) > math.MaxUint16 {
			return ""
		}
	}
	binary.LittleEndian.PutUint16(data[2*maxErrno:], uint16(len(data)))
	return string(data)
}

// Consume only the generated, private literal tables. Do not elide
// initializers with effects, or a variable another function can read.
// This uses the target's Linux messages even when cross-compiling.
func takeErrnos(pkg *ir.Package) string {
	tables := make(map[*ir.Name]*ir.AssignStmt)
	var names map[int]string
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, n := range fn.Body {
			as, ok := n.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || !constantTable(as.Y) {
				continue
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Defn != as || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Addrtaken() || x.Sym().Linkname != "" || x.Embed != nil || !x.Type().IsArray() || x.Type().Elem() != types.Types[types.TSTRING] {
				continue
			}
			switch x.Sym().Name {
			default:
				continue
			case "errors":
				names = make(map[int]string)
				for _, v := range as.Y.(*ir.CompLitExpr).List {
					k, ok := v.(*ir.KeyExpr)
					if !ok || !ir.IsConst(k.Key, constant.Int) || !ir.IsConst(k.Value, constant.String) {
						return ""
					}
					i := ir.Int64Val(k.Key)
					if i <= 0 || i > maxErrno {
						return ""
					}
					names[int(i)] = constant.StringVal(k.Value.Val())
				}
			case "signals":
			}
			tables[x] = as
		}
	}
	if len(names) == 0 {
		return ""
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && tables[x] == as {
				return false
			}
		}
		if x, ok := n.(*ir.Name); ok && tables[x] != nil {
			return true
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		if visit(fn) {
			return ""
		}
	}
	for _, fn := range pkg.Inits {
		if fn.IsPackageInit() {
			fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
				as, ok := n.(*ir.AssignStmt)
				if !ok {
					return false
				}
				x, ok := as.X.(*ir.Name)
				return ok && tables[x] == as
			})
		}
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return tables[x] != nil })
	return packErrnos(names)
}

// These two symbols are reserved in the checked syscall package.
// Even a declaration with a Go body must pass installFileOperation,
// which rejects replacements before they can export a count proof.
func descriptorOperation(fn *ir.Func) bool {
	return fn.Sym().Pkg.Path == "syscall" && (fn.Sym().Name == "Read" || fn.Sym().Name == "Write")
}

// A successful system call returns a count in [0,len(p)]. On error
// the result is -1. Both facts are checked by runtime.ownershipFileResult.
// Match the original result tuple, never a similarly named user function.
func descriptorCount(n, p *ir.Name, cond ir.Node) bool {
	as, ok := n.Defn.(*ir.AssignListStmt)
	if !ok || !as.Def || as.Op() != ir.OAS2 || len(as.Lhs) != 2 || as.Lhs[0] != n {
		return false
	}
	call := errorTuple(as.Rhs)
	if call == nil || len(call.Args) != 2 || call.Args[1] != p {
		return false
	}
	fn := directTarget(call)
	if fn == nil || !descriptorOperation(fn) || !typecheck.Target.OwnershipSummaries[fn].ErrorResult {
		return false
	}
	if negativeCount(cond, n) {
		return true
	}
	err, tag, nonNil := errorTest(cond)
	return nonNil && tag == "" && err != nil && err == as.Lhs[1] && err.Defn == as && !ir.Reassigned(err)
}

// All three declarations use the same static target-specific table.
// Only the two descriptor operations have a buffer and an error result.
func installFileOperation(pkg *ir.Package, fn *ir.Func, e *effects, table string) {
	sig := fn.Type()
	if !base.Flag.Std || base.Ctxt.Pkgpath != "syscall" || fn.Sym().Pkg != types.LocalPkg || fn.Sym().Linkname != "" ||
		len(fn.Body) != 0 || fn.Pragma != ir.Noescape || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.NumParams() == 0 || sig.Param(0).Type != types.Types[types.TINT] || table == "" {
		reject(fn, "invalid file operation declaration or error table")
		return
	}
	var args ir.Nodes
	for _, p := range sig.Params() {
		x, _ := p.Nname.(*ir.Name)
		if x == nil || ir.IsBlank(x) || x.Curfn != fn || x.Class != ir.PPARAM {
			reject(fn, "missing file operation parameter")
			return
		}
		args = append(args, x)
	}
	var name string
	switch fn.Sym().Name {
	case "errnoText":
		if len(args) != 1 || sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TSTRING] {
			reject(fn, "invalid system error declaration")
			return
		}
		name = "ownershipErrnoText"
	case "Read", "Write":
		if len(args) != 2 || !types.Identical(sig.Param(1).Type, types.NewSlice(types.Types[types.TUINT8])) ||
			sig.NumResults() != 2 || sig.Result(0).Type != types.Types[types.TINT] || sig.Result(1).Type != types.ErrorType {
			reject(fn, "invalid file buffer or result type")
			return
		}
		name = "ownershipWriteFD"
		if fn.Sym().Name == "Read" {
			name = "ownershipReadFD"
			e.pass(args[1].(*ir.Name), nil)
		}
		// The result uses the same text and identity pair as other checked
		// errors. The runtime parks main before entering the kernel
		// and passes only the base and length of the borrowed buffer.
		saveSummary(pkg, fn, ir.OwnershipSummary{ErrorResult: true, ElementsOnly: true, Schedules: true})
		replaceResults(fn, 1, types.TSTRING, types.TSTRING)
	default:
		reject(fn, "unknown file operation")
		return
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		pos := fn.Pos()
		args.Append(ir.NewString(pos, table))
		call := typecheck.Call(pos, typecheck.LookupRuntime(name), args, false)
		fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{call}))}
	})
}

// A comparison against a constant syscall.Errno examines its numeric
// identity, independently of the error text. Never discard conversion
// operands or infer identity for an arbitrary integer error type.
func errnoConstant(v ir.Node) (string, bool) {
	if conv, ok := v.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVIFACE && conv.Type() == types.ErrorType && inertValue(conv, nil) {
		v = conv.X
	}
	if !ir.IsConst(v, constant.Int) || len(v.Init()) != 0 {
		return "", false
	}
	sym := v.Type().Sym()
	if v.Type().Kind() != types.TUINTPTR || sym == nil || sym.Pkg == nil || sym.Pkg.Path != "syscall" || sym.Name != "Errno" {
		return "", false
	}
	n, ok := constant.Uint64Val(v.Val())
	if !ok || n == 0 || n > maxErrno {
		return "", false
	}
	return errnoTag(int(n)), true
}

// Mirror syscall.Errno.Is for the supported linux/amd64 target.
// ENOTSUP and EOPNOTSUPP have the same value. The compilation host
// may use other numbers. Only the first argument can implement Is.
func errnoMatches(test *ir.BinaryExpr) []string {
	x, tag, _ := errorTest(test)
	if x == nil {
		return nil
	}
	var extra []string
	for _, group := range []struct {
		target string
		codes  []int
	}{
		{"internal/oserror.ErrPermission", []int{13, 1}}, // EACCES, EPERM
		{"internal/oserror.ErrExist", []int{17, 39}},     // EEXIST, ENOTEMPTY
		{"internal/oserror.ErrNotExist", []int{2}},       // ENOENT
		{"errors.ErrUnsupported", []int{38, 95}},         // ENOSYS, ENOTSUP
	} {
		for _, code := range group.codes {
			if x == test.X && tag == group.target {
				extra = append(extra, errnoTag(code))
			}
			if x == test.Y && tag == errnoTag(code) {
				return []string{group.target}
			}
		}
	}
	return extra
}

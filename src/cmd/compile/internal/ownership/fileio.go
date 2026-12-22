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

// DescriptorOperation reports whether the checked syscall package
// reserves name for a synchronous descriptor operation.
func DescriptorOperation(name string) bool {
	switch name {
	case "Read", "Write", "Pread", "Pwrite", "Openat", "Close", "Fstat":
		return true
	}
	return false
}

func descriptorOperation(fn *ir.Func) bool {
	return fn.Sym().Pkg.Path == "syscall" && DescriptorOperation(fn.Sym().Name)
}

// Declare the effects before error lowering. Ordinary Go wrappers in
// syscall must see the same checked result as an importing package.
// Install the runtime call only after the result ABI is final.
type fileOperations map[*ir.Func]string

func planFileOperations(pkg *ir.Package, table string) fileOperations {
	if base.Ctxt.Pkgpath != "syscall" || !base.Flag.Std {
		return nil
	}
	ops := make(fileOperations)
	for _, fn := range pkg.Funcs {
		if fn.IsPackageInit() || fn.Sym().Pkg != types.LocalPkg {
			continue
		}
		if len(fn.Body) != 0 && !descriptorOperation(fn) && fn.Sym().Name != "errnoText" {
			continue
		}
		target, fact := fileOperation(fn, table)
		if target != "" {
			ops[fn] = target
			if fact.ErrorResult {
				saveSummary(pkg, fn, fact)
			}
		}
	}
	return ops
}

func fileOperation(fn *ir.Func, table string) (string, ir.OwnershipSummary) {
	var fact ir.OwnershipSummary
	sig := fn.Type()
	if fn.Sym().Linkname != "" || len(fn.Body) != 0 ||
		fn.Pragma != ir.Noescape || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.NumParams() == 0 || sig.Param(0).Type != types.Types[types.TINT] || table == "" {
		reject(fn, "invalid file operation declaration or error table")
		return "", fact
	}
	for _, p := range sig.Params() {
		x, _ := p.Nname.(*ir.Name)
		if x == nil || ir.IsBlank(x) || x.Curfn != fn || x.Class != ir.PPARAM {
			reject(fn, "missing file operation parameter")
			return "", fact
		}
	}

	op := fn.Sym().Name
	n, results := sig.NumParams(), 2
	switch op {
	case "errnoText":
		if n != 1 || sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TSTRING] {
			reject(fn, "invalid system error declaration")
			return "", fact
		}
		return "ownershipErrnoText", fact
	case "Openat":
		if n != 4 || sig.Param(1).Type != types.Types[types.TSTRING] ||
			sig.Param(2).Type != types.Types[types.TINT] || sig.Param(3).Type != types.Types[types.TUINT32] {
			reject(fn, "invalid file open declaration")
			return "", fact
		}
		op = "Open"
	case "Fstat":
		if n != 2 || !statPointer(sig.Param(1).Type) {
			reject(fn, "invalid file status declaration")
			return "", fact
		}
		results = 1
	case "Close":
		if n != 1 {
			reject(fn, "invalid file close declaration")
			return "", fact
		}
		results = 1
	case "Read", "Write", "Pread", "Pwrite":
		valid := n == 2
		if op == "Pread" || op == "Pwrite" {
			valid = n == 3 && sig.Param(2).Type == types.Types[types.TINT64]
		}
		if !valid || !types.Identical(sig.Param(1).Type, types.NewSlice(types.Types[types.TUINT8])) {
			reject(fn, "invalid file buffer or result type")
			return "", fact
		}
		fact.ElementsOnly = true
		fact.CountParam = 2
	default:
		reject(fn, "unknown file operation")
		return "", fact
	}
	if sig.NumResults() != results || sig.Result(results-1).Type != types.ErrorType ||
		results == 2 && sig.Result(0).Type != types.Types[types.TINT] {
		reject(fn, "invalid file buffer or result type")
		return "", fact
	}
	fact.ErrorResult = true
	// Even a local path conversion failure passes through the
	// descriptor scheduling boundary before returning to the caller.
	fact.Schedules = true
	return "ownership" + op + "FD", fact
}

// Linux/amd64 fstat writes 144 bytes, including the reserved suffix.
// Check the target definition before granting a raw kernel write. Even
// a pointer-free replacement can be unsuitable (for example, a bool).
func statPointer(t *types.Type) bool {
	if !t.IsPtr() {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.Sym().Name != "Stat_t" || s.Size() != 144 || s.HasPointers() {
		return false
	}
	fields := s.Fields()
	prefix := [...]types.Kind{
		types.TUINT64, types.TUINT64, types.TUINT64, // Dev, Ino, Nlink
		types.TUINT32, types.TUINT32, types.TUINT32, types.TINT32, // Mode, Uid, Gid, padding
		types.TUINT64, types.TINT64, types.TINT64, types.TINT64, // Rdev, Size, Blksize, Blocks
	}
	if len(fields) != len(prefix)+4 {
		return false
	}
	for i, k := range prefix {
		if fields[i].Type.Kind() != k {
			return false
		}
	}
	for _, f := range fields[len(prefix) : len(fields)-1] {
		ts := f.Type
		if !ts.IsStruct() || ts.NumFields() != 2 || ts.Field(0).Type.Kind() != types.TINT64 || ts.Field(1).Type.Kind() != types.TINT64 {
			return false
		}
	}
	tail := fields[len(fields)-1].Type
	return tail.IsArray() && tail.NumElem() == 3 && tail.Elem().Kind() == types.TINT64
}

func installFileOperation(fn *ir.Func, target string, e *effects, table string) {
	var args ir.Nodes
	for _, p := range fn.Type().Params() {
		args = append(args, p.Nname.(*ir.Name))
	}
	var subst []*types.Type
	switch fn.Sym().Name {
	case "Fstat":
		subst = []*types.Type{args[1].Type().Elem()}
		fallthrough
	case "Read", "Pread":
		e.pass(args[1].(*ir.Name), nil)
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		pos := fn.Pos()
		args.Append(ir.NewString(pos, table))
		call := typecheck.Call(pos, typecheck.LookupRuntime(target, subst...), args, false)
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

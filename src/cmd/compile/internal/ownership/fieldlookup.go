// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"fmt"
	"go/constant"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Field and NumField are mandatory intrinsics. A call must match the
// source declaration before we can change its signature or replace it
// with a constant. There is no general interface implementation.
func fieldIntrinsic(fn *ir.Func) bool {
	if fn == nil || fn.Sym() == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "internal/ownership" {
		return false
	}
	sig := fn.Type()
	if fn.Sym().Linkname != "" || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.NumParams() < 2 || !sig.Param(0).Type.IsEmptyInterface() || sig.Param(1).Type != types.Types[types.TSTRING] {
		return false
	}
	switch fn.Sym().Name {
	case "NumField":
		return sig.NumParams() == 2 && sig.NumResults() == 1 && sig.Result(0).Type == types.Types[types.TINT]
	case "Field":
		return sig.NumParams() == 3 && sig.Param(2).Type == types.Types[types.TINT] &&
			sig.NumResults() == 4 && sig.Result(0).Type == types.Types[types.TSTRING] &&
			sig.Result(1).Type == types.Types[types.TUINT64] && sig.Result(2).Type == types.Types[types.TINT] && sig.Result(3).Type == types.Types[types.TUINT64]
	}
	return false
}

// An unsupported arm of a type switch is safe to omit only when
// specialization has ruled it out. No runtime branch implements this
// operation, even in an unoptimized build.
func staticFailure(fn *ir.Func) bool {
	if fn == nil || fn.Sym() == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "internal/ownership" || fn.Sym().Name != "Unreachable" || fn.Sym().Linkname != "" {
		return false
	}
	t := fn.Type()
	return t.Recv() == nil && !t.HasShape() && !t.IsVariadic() && t.NumParams() == 1 && t.Param(0).Type == types.Types[types.TSTRING] && t.NumResults() == 0
}

// StaticOperation reports the compiler-only operations in internal/ownership.
// The definition pass also verifies their exact signatures.
func StaticOperation(name string) bool {
	return name == "Field" || name == "NumField" || name == "Unreachable"
}

func takeFieldIntrinsic(pkg *ir.Package) {
	if !base.Flag.Std || base.Ctxt.Pkgpath != "internal/ownership" {
		return
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if !StaticOperation(fn.Sym().Name) {
			return false
		}
		if !fieldIntrinsic(fn) && !staticFailure(fn) || len(fn.Body) != 0 || fn.Pragma != ir.Noescape {
			reject(fn, "invalid declaration of internal/ownership."+fn.Sym().Name)
		}
		markIntrinsic(pkg, fn)
		return true
	})
}

// Only surviving type switch arms require concrete field information.
// Every generated selector and return goes through the same ownership
// and frame checks as a handwritten function.
func lowerFieldLookups(pkg *ir.Package) {
	if types.PkgMap()["internal/ownership"] == nil {
		return
	}
	lookups := make(fieldLookups)
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		ir.EditChildrenWithHidden(n, edit)
		target := directTarget(n)
		if staticFailure(target) {
			call := n.(*ir.CallExpr)
			reason := "cannot prove this call unreachable"
			if len(call.Args) == 1 && ir.IsConst(call.Args[0], constant.String) {
				reason = ir.StringVal(call.Args[0])
			}
			reject(call, reason)
		}
		if fieldIntrinsic(target) {
			call := n.(*ir.CallExpr)
			if interfaceCall(call, nil, target.Type().NumParams()) {
				return lookups.lower(call)
			}
		}
		return n
	}
	for _, fn := range pkg.Funcs {
		for _, stmt := range fn.Body {
			edit(stmt)
		}
	}
}

type fieldLookup struct {
	typ  *types.Type
	spec string
}

// Keep these kinds in sync with internal/ownership.
const (
	fieldSigned = iota + 1
	fieldUnsigned
	fieldBoolean
)

type fieldInfo struct {
	index   int
	name    string
	options uint64
}

// Resolve simple tagged field names once. Only accept unambiguous,
// unescaped labels. Leave the meaning of options to the caller.
// A method or embedding can change dispatch even when no explicit
// selector appears in the source program.
func (l fieldLookup) fields() ([]fieldInfo, error) {
	t := l.typ
	if !t.IsStruct() || !smallAggregate(t) || t.HasShape() || t.IsFullyInstantiated() || len(t.Methods()) != 0 {
		return nil, fmt.Errorf("requires a plain record without methods")
	}
	key, options, _ := strings.Cut(l.spec, ",")
	allowed := strings.Split(options, ",")
	if key == "" || len(allowed) > 64 {
		return nil, fmt.Errorf("invalid tag specification %q", l.spec)
	}
	var fields []fieldInfo
	seen := make(map[string]bool)
	for i, f := range t.Fields() {
		if f.Embedded != 0 {
			return nil, fmt.Errorf("embedded field %v requires method and field resolution", f.Sym)
		}
		if f.Sym == nil || !types.IsExported(f.Sym.Name) {
			continue
		}
		tag := reflect.StructTag(f.Note).Get(key)
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Sym.Name
		}
		for _, r := range name {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%()*+-./:;=?@[]^_{|}~ ", r) {
				return nil, fmt.Errorf("field %v needs a quoted or escaped label", f.Sym)
			}
		}
		if seen[name] {
			return nil, fmt.Errorf("ambiguous field label %q", name)
		}
		seen[name] = true
		if !wordScalar(f.Type) || len(f.Type.Methods()) != 0 {
			return nil, fmt.Errorf("field %v requires a non-scalar or custom encoding", f.Sym)
		}
		var flags uint64
		for opt := range strings.SplitSeq(opts, ",") {
			if opt == "" {
				continue
			}
			bit := slices.Index(allowed, opt)
			if bit < 0 {
				return nil, fmt.Errorf("field %v has unsupported option %q", f.Sym, opt)
			}
			flags |= 1 << bit
		}
		fields = append(fields, fieldInfo{i, name, flags})
	}
	return fields, nil
}

// Build a balanced dispatch over the visible fields. Each successful
// leaf reads one typed selector. No offset arithmetic, unsafe pointers
// or runtime type descriptor survives specialization.
func (l fieldLookup) declare(pos src.XPos, fields []fieldInfo, id int) *ir.Func {
	integer, str, word := types.Types[types.TINT], types.Types[types.TSTRING], types.Types[types.TUINT64]
	params := []*types.Field{
		types.NewField(pos, typecheck.Lookup("v"), l.typ),
		types.NewField(pos, typecheck.Lookup("index"), integer),
	}
	results := []*types.Field{
		types.NewField(pos, nil, str),
		types.NewField(pos, nil, word),
		types.NewField(pos, nil, integer),
		types.NewField(pos, nil, word),
	}
	fn := ir.NewFunc(pos, pos, typecheck.LookupNum(".ownershipField.", id), types.NewSignature(nil, params, results))
	typecheck.DeclFunc(fn)
	defer typecheck.FinishFuncBody()
	fn.Pragma = ir.Noinline
	v, index := fn.Dcl[0], fn.Dcl[1]
	ret := func(f fieldInfo, kind int64, value ir.Node) ir.Node {
		return typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{
			ir.NewString(pos, f.name),
			ir.NewBasicLit(pos, word, constant.MakeUint64(f.options)),
			ir.NewInt(pos, kind),
			typecheck.Conv(value, word),
		}))
	}
	test := func(op ir.Op, n int) ir.Node { return ir.NewBinaryExpr(pos, op, index, ir.NewInt(pos, int64(n))) }
	missing := func() ir.Node { return ret(fieldInfo{}, 0, ir.NewInt(pos, 0)) }
	if len(fields) == 0 {
		fn.Body = ir.Nodes{missing()}
		return fn
	}
	leaf := func(i int) ir.Node {
		f := fields[i]
		x := typecheck.DotField(pos, v, f.index)
		if x.Type().IsBoolean() {
			yes := ret(f, fieldBoolean, ir.NewInt(pos, 1))
			no := ret(f, fieldBoolean, ir.NewInt(pos, 0))
			return typecheck.Stmt(ir.NewIfStmt(pos, x, ir.Nodes{yes}, ir.Nodes{no}))
		}
		if x.Type().IsSigned() {
			return ret(f, fieldSigned, x)
		}
		return ret(f, fieldUnsigned, x)
	}
	outside := ir.NewLogicalExpr(pos, ir.OOROR, test(ir.OLT, 0), test(ir.OGE, len(fields)))
	fn.Body = ir.Nodes{typecheck.Stmt(ir.NewIfStmt(pos, outside, ir.Nodes{missing()}, nil)), fieldTree(pos, index, len(fields), leaf)}
	return fn
}

// fieldTree selects a leaf in logarithmic depth. The caller must guard
// the index or prove it lies in [0, count) before calling the helper.
func fieldTree(pos src.XPos, index ir.Node, count int, leaf func(int) ir.Node) ir.Node {
	var build func(int, int) ir.Node
	build = func(lo, hi int) ir.Node {
		if hi-lo == 1 {
			return leaf(lo)
		}
		mid := lo + (hi-lo)/2
		test := ir.NewBinaryExpr(pos, ir.OLT, index, ir.NewInt(pos, int64(mid)))
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{build(lo, mid)}, ir.Nodes{build(mid, hi)}))
	}
	return build(0, count)
}

// Share one selection and one balanced lookup per concrete layout
// and tag specification. This also exposes the exact trip count to
// the ordinary worker progress proof.
type fieldLookups map[fieldLookup]*taggedFields

type taggedFields struct {
	fields []fieldInfo
	id     int
	fn     *ir.Func
}

func (lookups fieldLookups) lower(call *ir.CallExpr) ir.Node {
	v, ok := call.Args[0].(*ir.Name)
	tag := call.Args[1]
	if !ok || v.Class != ir.PPARAM || v.Addrtaken() || v.IsClosureVar() ||
		len(v.Init()) != 0 || !ir.IsConst(tag, constant.String) || len(tag.Init()) != 0 ||
		len(call.Init()) != 0 || len(call.Fun.Init()) != 0 {
		reject(call, "field lookup requires a specialized parameter and a literal tag key")
		return call
	}
	l := fieldLookup{v.Type(), ir.StringVal(tag)}
	projection, seen := lookups[l]
	if !seen {
		fields, err := l.fields()
		if err != nil {
			key, _, _ := strings.Cut(l.spec, ",")
			base.ErrorfAt(call.Pos(), 0, "ownership: %s field lookup for %v: %v", key, l.typ, err)
			lookups[l] = nil
			return call
		}
		projection = &taggedFields{fields: fields, id: len(lookups)}
		lookups[l] = projection
	}
	if projection == nil {
		return call
	}
	if len(call.Args) == 2 {
		return ir.NewBasicLit(call.Pos(), types.Types[types.TINT], constant.MakeInt64(int64(len(projection.fields))))
	}
	if projection.fn == nil {
		projection.fn = l.declare(call.Pos(), projection.fields, projection.id)
	}
	call.Fun = projection.fn.Nname
	call.Args = ir.Nodes{v, call.Args[2]}
	call.SetType(projection.fn.Type().ResultsTuple())
	return call
}

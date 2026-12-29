// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Inspect the defining package before unused methods are pruned. Boxing
// an error must never run user code. Its message can be recorded at that
// point only if the eventual Error call has a constant, effect-free result.
func recordErrorCodes(pkg *ir.Package) map[*types.Type]string {
	var stateless map[*types.Type]string
	for _, fn := range pkg.Funcs {
		sig := fn.Type()
		r := sig.Recv()
		if r == nil || sig.NumParams() != 0 || sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TSTRING] ||
			fn.Wrapper() || fn.ABIWrapper() || fn.Pragma&^ir.Noinline != 0 || fn.Sym().Linkname != "" {
			continue
		}
		_, method := types.SplitMethSuffix(fn.Sym().Name)
		t := r.Type
		if method != ".Error" || t.Sym() == nil || t.Sym().Pkg != types.LocalPkg {
			continue
		}
		if EmptyStruct(t) && !t.HasShape() && !t.IsFullyInstantiated() && !customMatch(t) && len(fn.Body) == 1 {
			if msg := singleReturn(fn.Body[0]); msg != nil && ir.IsConst(msg, constant.String) {
				if stateless == nil {
					stateless = make(map[*types.Type]string)
				}
				stateless[t] = ir.StringVal(msg)
			}
		}
		if !codeType(t) {
			continue
		}
		if messages := codeMessages(fn.Body, r.Nname); messages != nil {
			if pkg.OwnershipErrorCodes == nil {
				pkg.OwnershipErrorCodes = make(map[*types.Type]map[string]string)
			}
			pkg.OwnershipErrorCodes[t] = messages
		}
	}
	return stateless
}

func codeType(t *types.Type) bool {
	return (t.IsInteger() || t.IsBoolean() || t.IsString()) && t.Sym() != nil && t.Sym().Pkg != nil && !t.IsFullyInstantiated() && !t.HasShape() && !customMatch(t)
}

// Accept a literal return or a switch on the unmodified receiver. Each
// arm must return its own literal. The default can follow the switch.
func codeMessages(body ir.Nodes, recv types.Object) map[string]string {
	if len(body) == 0 || len(body) > 2 {
		return nil
	}
	message := func(n ir.Node) (string, bool) {
		x := singleReturn(n)
		if x == nil || !ir.IsConst(x, constant.String) {
			return "", false
		}
		return ir.StringVal(x), true
	}
	sw, ok := body[0].(*ir.SwitchStmt)
	if !ok {
		if text, ok := message(body[0]); ok && len(body) == 1 {
			return map[string]string{"": text}
		}
		return nil
	}
	if sw.Tag == nil || sw.Tag != recv || len(sw.Init()) != 0 || sw.Label != nil || len(sw.Compiled) != 0 {
		return nil
	}
	table := make(map[string]string)
	for _, arm := range sw.Cases {
		if arm.Var != nil || len(arm.Init()) != 0 || len(arm.RTypes) != 0 || len(arm.Body) != 1 {
			return nil
		}
		text, ok := message(arm.Body[0])
		if !ok {
			return nil
		}
		if len(arm.List) == 0 {
			table[""] = text
		}
		for _, key := range arm.List {
			if key.Op() != ir.OLITERAL || len(key.Init()) != 0 || key.Type() != recv.Type() {
				return nil
			}
			table[key.Val().ExactString()] = text
		}
	}
	if len(body) == 2 {
		if _, ok := table[""]; ok {
			return nil
		}
		text, ok := message(body[1])
		if !ok {
			return nil
		}
		table[""] = text
	}
	if _, ok := table[""]; !ok {
		return nil
	}
	return table
}

// Equality of scalar errors depends on both the concrete type and its
// value. Importers can reconstruct this identity without the method body.
// NUL separators distinguish these tags from package sentinels, and the
// length distinguishes them from the two-byte syscall tags.
func errorCode(n ir.Node) (key, tag string) {
	if c, ok := n.(*ir.ConvExpr); ok && c.Op() == ir.OCONVIFACE && c.Type() == types.ErrorType && inertValue(c, nil) {
		n = c.X
	}
	if n.Op() != ir.OLITERAL || len(n.Init()) != 0 || !codeType(n.Type()) {
		return "", ""
	}
	s := n.Type().Sym()
	key = n.Val().ExactString()
	return key, "\x00" + s.Pkg.Path + "\x00" + s.Name + "\x00" + key
}

func constantError(n ir.Node) (text, tag string) {
	if text, tag := staticErrno(n); tag != "" {
		return text, tag
	}
	pkg := typecheck.Target
	c, ok := n.(*ir.ConvExpr)
	if !ok || c.Op() != ir.OCONVIFACE || pkg == nil || pkg.PackageOwnership == nil {
		return "", ""
	}
	messages := pkg.OwnershipErrorCodes[c.X.Type()]
	if messages == nil {
		return "", ""
	}
	key, tag := errorCode(c)
	if tag == "" {
		return "", ""
	}
	text, ok = messages[key]
	if !ok {
		text = messages[""]
	}
	return text, tag
}

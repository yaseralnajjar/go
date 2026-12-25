// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"errors"
	"go/constant"
	"go/token"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
)

// A nil error has the empty tag. Every sentinel tag contains a dot,
// separating the package path from an identifier. A fresh error has
// neither identity. Its tag supports comparisons with nil and sentinels,
// never comparisons between two fresh instances.
const freshErrorTag = "!"

func sentinelName(n ir.Node) (*ir.Name, bool) {
	x, ok := n.(*ir.Name)
	if !ok || x.Class != ir.PEXTERN || x.Type() != types.ErrorType {
		return nil, false
	}
	_, ok = typecheck.Target.OwnershipSentinels[x]
	return x, ok
}

func sentinelTag(x *ir.Name) string {
	return typecheck.Target.OwnershipSentinels[x].Tag
}

func saveSentinel(pkg *ir.Package, x *ir.Name, fact ir.OwnershipSentinel) {
	if pkg.OwnershipSentinels == nil {
		pkg.OwnershipSentinels = make(map[*ir.Name]ir.OwnershipSentinel)
	}
	pkg.OwnershipSentinels[x] = fact
}

// A stateless error with a literal Error method compares by type. Two
// variables initialized from the same empty struct must share a tag.
// Restrict this to direct local definitions with no matching hooks.
func statelessError(stateless map[*types.Type]string, n ir.Node) (ir.OwnershipSentinel, bool) {
	var zero ir.OwnershipSentinel
	c, ok := n.(*ir.ConvExpr)
	if !ok || c.Op() != ir.OCONVIFACE || !c.Implicit() || len(c.Init()) != 0 || c.TypeWord != nil || c.SrcRType != nil || c.ElemRType != nil || c.ElemElemRType != nil {
		return zero, false
	}
	lit, ok := c.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || len(lit.List) != 0 {
		return zero, false
	}
	t := lit.Type()
	msg, ok := stateless[t]
	if !ok {
		return zero, false
	}
	return ir.OwnershipSentinel{Tag: t.Sym().Pkg.Path + "." + t.Sym().Name, Text: msg}, true
}

// Omit only an exact declaration in the generated initializer. No
// initializers with user effects, reads of package state or dynamic
// messages can become constants. The final audit must consume every
// remaining reference, including writes in other packages.
func collectSentinels(pkg *ir.Package, stateless map[*types.Type]string) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		// Only a prefix of effect-free declarations can be folded by
		// concrete type. A prior initializer might observe a zero interface.
		facts := stateless
		fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
			if recordSentinel(pkg, n, facts) {
				return true
			}
			facts = nil
			return false
		})
	}
	if len(pkg.OwnershipSentinels) > 0 {
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool {
			_, ok := pkg.OwnershipSentinels[x]
			return ok && x.Sym().Pkg == types.LocalPkg
		})
	}
}

func recordSentinel(pkg *ir.Package, n ir.Node, stateless map[*types.Type]string) bool {
	as, ok := n.(*ir.AssignStmt)
	if !ok || len(as.Init()) != 0 || as.Y == nil {
		return false
	}
	x, ok := as.X.(*ir.Name)
	if !ok || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Type() != types.ErrorType ||
		x.Defn != as || x.Addrtaken() || ir.IsBlank(x) || x.Embed != nil || x.Sym().Linkname != "" {
		return false
	}
	// Go has already ordered initializers by dependency. A direct
	// copy of a checked error preserves its original identity.
	if src, ok := sentinelName(as.Y); ok && len(as.Y.Init()) == 0 {
		saveSentinel(pkg, x, pkg.OwnershipSentinels[src])
		return true
	}
	if fact, ok := statelessError(stateless, as.Y); ok {
		saveSentinel(pkg, x, fact)
		return true
	}
	call := messageCall(as.Y)
	if call == nil || !staticMessage(call) {
		return false
	}
	saveSentinel(pkg, x, ir.OwnershipSentinel{
		Tag:  x.Sym().Pkg.Path + "." + x.Sym().Name,
		Text: constant.StringVal(call.Args[0].Val()),
	})
	return true
}

func verifySentinels(pkg *ir.Package) {
	if len(pkg.OwnershipSentinels) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
		if v, ok := n.(*ir.UnaryExpr); ok {
			if src, ok := staticPanic(v); ok && src.sentinel != nil {
				for _, init := range v.Init() {
					if check(init) {
						return true
					}
				}
				return false
			}
		}
		if _, ok := sentinelName(n); ok {
			reject(n, "package error must be immutable and used only in a comparison, a checked return or an Error call")
			return true
		}
		return ir.DoChildrenWithHidden(n, check)
	}
	for _, fn := range pkg.Funcs {
		if check(fn) {
			return
		}
	}
}

// WriteSentinel preserves the constructing symbol through each copy.
// Both lengths are explicit so a truncated or extended payload cannot
// become a different message. Text can contain arbitrary bytes.
func WriteSentinel(w *bytes.Buffer, x *ir.Name) {
	fact, ok := typecheck.Target.OwnershipSentinels[x]
	if !ok {
		return
	}
	w.WriteString(summaryMagic)
	w.WriteByte(objabi.OwnershipVersion)
	var size [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(size[:], uint64(len(fact.Tag)))
	w.Write(size[:n])
	n = binary.PutUvarint(size[:], uint64(len(fact.Text)))
	w.Write(size[:n])
	w.WriteString(fact.Tag)
	w.WriteString(fact.Text)
}

// ReadSentinel validates the complete object extension before recording
// a fact. Even an empty message has a header and a nonempty identity.
func ReadSentinel(r *strings.Reader, x *ir.Name) error {
	if x.Type() != types.ErrorType || x.Sym().Linkname != "" || ir.IsBlank(x) {
		return errors.New("invalid sentinel variable")
	}
	var header [len(summaryMagic) + 1]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:len(summaryMagic)]) != summaryMagic || header[len(summaryMagic)] != objabi.OwnershipVersion {
		return errors.New("invalid sentinel header")
	}
	size, ok := summaryUint(r)
	length, valid := summaryUint(r)
	if !ok || !valid || size < 3 || size > uint64(r.Len()) || length != uint64(r.Len())-size {
		return errors.New("invalid sentinel lengths")
	}
	data := make([]byte, r.Len())
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	tag := string(data[:size])
	i := strings.LastIndexByte(tag, '.')
	if i <= 0 || !utf8.ValidString(tag) || strings.IndexByte(tag, 0) >= 0 || !token.IsIdentifier(tag[i+1:]) || tag[i+1:] == "_" {
		return errors.New("invalid sentinel identity")
	}
	saveSentinel(typecheck.Target, x, ir.OwnershipSentinel{Tag: tag, Text: string(data[size:])})
	return nil
}

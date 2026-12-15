// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"errors"
	"go/constant"
	"io"
	"slices"
	"strings"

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
	return x.Sym().Pkg.Path + "." + x.Sym().Name
}

func saveSentinel(pkg *ir.Package, x *ir.Name, text string) {
	if pkg.OwnershipSentinels == nil {
		pkg.OwnershipSentinels = make(map[*ir.Name]string)
	}
	pkg.OwnershipSentinels[x] = text
}

// Omit only an exact declaration in the generated initializer. No
// initializers with user effects, reads of package state or dynamic
// messages can become constants. The final audit must consume every
// remaining reference, including writes in other packages.
func collectSentinels(pkg *ir.Package) {
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
			as, ok := n.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || as.Y == nil {
				return false
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Type() != types.ErrorType ||
				x.Defn != as || x.Addrtaken() || ir.IsBlank(x) || x.Embed != nil || x.Sym().Linkname != "" {
				return false
			}
			call := messageCall(as.Y)
			if call == nil || !staticMessage(call) {
				return false
			}
			saveSentinel(pkg, x, constant.StringVal(call.Args[0].Val()))
			return true
		})
	}
	if len(pkg.OwnershipSentinels) > 0 {
		pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool {
			_, ok := pkg.OwnershipSentinels[x]
			return ok && x.Sym().Pkg == types.LocalPkg
		})
	}
}

func verifySentinels(pkg *ir.Package) {
	if len(pkg.OwnershipSentinels) == 0 {
		return
	}
	var check func(ir.Node) bool
	check = func(n ir.Node) bool {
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

// WriteSentinel appends the verified literal to the variable's object
// extension. The importing package derives identity from the symbol.
func WriteSentinel(w *bytes.Buffer, x *ir.Name) {
	text, ok := typecheck.Target.OwnershipSentinels[x]
	if !ok {
		return
	}
	w.WriteString(summaryMagic)
	w.WriteByte(objabi.OwnershipVersion)
	var size [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(size[:], uint64(len(text)))
	w.Write(size[:n])
	w.WriteString(text)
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
	if !ok || size != uint64(r.Len()) {
		return errors.New("invalid sentinel length")
	}
	data := make([]byte, r.Len())
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	saveSentinel(typecheck.Target, x, string(data))
	return nil
}

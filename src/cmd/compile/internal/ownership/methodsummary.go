// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"encoding/binary"
	"errors"
	"io"
	"strings"
)

// Methods share their declaring type's extension in unified export data.
// Append one directory after the last ordinary method extension. Include
// the names and arities so a reordering cannot silently rebind effects.
const methodMagic = "GoOM"

func methodBorrows(sig *types.Type) bool {
	for _, p := range sig.RecvParams() {
		if pointer(p.Type) || view(p.Type) {
			return true
		}
	}
	return false
}

// WriteMethodSummaries emits only methods whose arguments can alias
// caller storage. The receiver is always formal zero.
func WriteMethodSummaries(w *bytes.Buffer, methods []*types.Field) {
	started := false
	var tmp [binary.MaxVarintLen64]byte
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		if !supportedMethod(fn) || !methodBorrows(fn.Type()) {
			continue
		}
		fact, ok := typecheck.Target.OwnershipSummaries[fn]
		count := len(fn.Type().RecvParams())
		if !ok || fact.Unwinds || fact.Result != 0 || len(fact.ReadOnly) != (count+7)/8 {
			base.ErrorfAt(fn.Pos(), 0, "ownership: missing checked method body for %v", fn)
			base.ErrorExit()
		}
		if !started {
			w.WriteString(methodMagic)
			w.WriteByte(objabi.OwnershipVersion)
			started = true
		}
		w.Write(binary.AppendUvarint(tmp[:0], uint64(len(m.Sym.Name))))
		w.WriteString(m.Sym.Name)
		w.Write(binary.AppendUvarint(tmp[:0], uint64(count)))
		w.Write(fact.ReadOnly)
	}
}

// ReadMethodSummaries publishes the directory atomically. A missing
// directory cannot certify a borrowing method at a call site.
func ReadMethodSummaries(r *strings.Reader, methods []*types.Field) error {
	var header [len(methodMagic) + 1]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:len(methodMagic)]) != methodMagic || header[len(methodMagic)] != objabi.OwnershipVersion {
		return errors.New("invalid method summary header")
	}
	facts := make(map[*ir.Func]ir.OwnershipSummary)
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		if !supportedMethod(fn) || !methodBorrows(fn.Type()) {
			continue
		}
		size, ok := summaryUint(r)
		if !ok || size != uint64(len(m.Sym.Name)) {
			return errors.New("invalid method name length")
		}
		name := make([]byte, len(m.Sym.Name))
		if _, err := io.ReadFull(r, name); err != nil || string(name) != m.Sym.Name {
			return errors.New("method name mismatch")
		}
		params := fn.Type().RecvParams()
		count, ok := summaryUint(r)
		if !ok || count != uint64(len(params)) {
			return errors.New("invalid method arity")
		}
		bits, err := readBitmap(r, len(params))
		if err != nil {
			return err
		}
		for i, f := range params {
			if readsParam(bits, i) && !borrowFormal(f) {
				return errors.New("ineligible method formal")
			}
		}
		facts[fn] = ir.OwnershipSummary{ReadOnly: bits}
	}
	if r.Len() != 0 || len(facts) == 0 {
		return errors.New("invalid method directory length")
	}
	for fn, fact := range facts {
		saveSummary(typecheck.Target, fn, fact)
	}
	return nil
}

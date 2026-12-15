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
const methodMagic = "GoM2"

// Only the method directory carries this refinement. A nonempty
// argument bounds the returned count as well as the next slice offset.
const boundedReadResult = staticErrorResult | 1<<7

// WriteMethodSummaries binds every supported method to the checked
// body. A zero arity is reserved for an omitted declaration. Every
// callable method has at least one argument, the receiver.
func WriteMethodSummaries(w *bytes.Buffer, methods []*types.Field) {
	started := false
	var tmp [binary.MaxVarintLen64]byte
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		if !supportedMethod(fn) {
			continue
		}
		fact, ok := typecheck.Target.OwnershipSummaries[fn]
		count := len(fn.Type().RecvParams())
		if !ok && len(fn.Body) == 0 {
			count = 0
		} else if !ok || fact.ErrorResult != errorSignature(m.Type) || fact.BoundedRead && !readCountSignature(m.Type) ||
			fact.Unwinds || fact.Result != 0 || fact.MinLength != 0 && !validPrefix(fn, fact) || len(fact.ReadOnly) != (count+7)/8 ||
			len(fact.ReceiverFields) != (receiverFieldCount(fn)+7)/8 {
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
		if count != 0 && fact.ErrorResult {
			if fact.BoundedRead {
				w.WriteByte(boundedReadResult)
			} else {
				w.WriteByte(staticErrorResult)
			}
		}
		if count != 0 && prefixCandidate(fn) {
			w.Write(binary.AppendUvarint(tmp[:0], fact.MinLength))
			if fact.MinLength != 0 {
				w.WriteByte(fact.WordOrder)
			}
		}
		if count != 0 && sliceReceiverOnly(fn) {
			if fact.ElementsOnly {
				w.WriteByte(1)
			} else {
				w.WriteByte(0)
			}
		}
		w.Write(fact.ReadOnly)
		w.Write(fact.ReceiverFields)
	}
}

// ReadMethodSummaries publishes the directory atomically. A missing
// directory cannot certify a method at a call site.
func ReadMethodSummaries(r *strings.Reader, methods []*types.Field) error {
	var header [len(methodMagic) + 1]byte
	if _, err := io.ReadFull(r, header[:]); err != nil || string(header[:len(methodMagic)]) != methodMagic || header[len(methodMagic)] != objabi.OwnershipVersion {
		return errors.New("invalid method summary header")
	}
	facts := make(map[*ir.Func]ir.OwnershipSummary)
	seen := false
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		if !supportedMethod(fn) {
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
		seen = true
		if ok && count == 0 {
			continue
		}
		if !ok || count != uint64(len(params)) {
			return errors.New("invalid method arity")
		}
		var fact ir.OwnershipSummary
		if errorSignature(fn.Type()) {
			kind, err := r.ReadByte()
			if err == nil && kind == boundedReadResult && readCountSignature(fn.Type()) {
				fact.BoundedRead = true
			} else if err != nil || kind != staticErrorResult {
				return errors.New("invalid method error result")
			}
			fact.ErrorResult = true
		}
		if prefixCandidate(fn) {
			fact.MinLength, ok = summaryUint(r)
			if !ok {
				return errors.New("invalid method slice length")
			}
			if fact.MinLength != 0 {
				order, err := r.ReadByte()
				if err != nil {
					return errors.New("missing method word order")
				}
				fact.WordOrder = order
			}
		}
		if sliceReceiverOnly(fn) {
			b, err := r.ReadByte()
			if err != nil || b > 1 {
				return errors.New("invalid slice receiver capacity flag")
			}
			fact.ElementsOnly = b == 1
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
		fields, err := readBitmap(r, receiverFieldCount(fn))
		if err != nil {
			return err
		}
		if len(fields) != 0 && allZero(fields) {
			return errors.New("empty receiver access set")
		}
		fact.ReadOnly, fact.ReceiverFields = bits, fields
		if fact.MinLength != 0 && !validPrefix(fn, fact) {
			return errors.New("invalid method slice length or word order")
		}
		facts[fn] = fact
	}
	if r.Len() != 0 || !seen {
		return errors.New("invalid method directory length")
	}
	for fn, fact := range facts {
		saveSummary(typecheck.Target, fn, fact)
	}
	return nil
}

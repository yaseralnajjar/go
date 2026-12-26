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
	"slices"
	"strings"
)

// Methods share their declaring type's extension in unified export data.
// Append one directory after the last ordinary method extension. Include
// the names and arities so a reordering cannot silently rebind effects.
const methodMagic = "GoM2"

// A writer has a slice result in source and an integer result after
// lowering. Distinguish its output bound from ordinary input prefixes.
const methodAppendWriter = 0xff

// Only the method directory carries these independent refinements.
// A nonempty buffer can bound a read count even if the method observes
// capacity. A capacity-independent method need not return a count.
const (
	methodBoundedRead  = 1 << 7
	boundedReadResult  = staticErrorResult | methodBoundedRead
	methodElementsOnly = 1 << 6
	methodFiniteRead   = 1 << 5
	methodProgressRead = 1 << 4
	methodSchedules    = 1 << 2
	methodAllLengths   = 1
)

// A field transfer or projection has no callable effect bits. Its
// marker precedes the arity, including the receiver. The consumer
// checks the corresponding body before binding the inputs.
const recordAccessTemplate = ^uint64(0)
const projectedErrorMethod = recordAccessTemplate - 1
const workMethod = recordAccessTemplate - 2
const countMethod = recordAccessTemplate - 3
const nonemptyMethod = recordAccessTemplate - 4
const staticReceiverMethod = recordAccessTemplate - 5

// A method may forward a count from any slice argument. Keep the
// earlier one-buffer encoding for an unconditional bound. In
// particular, a signed count on failure is never a BoundedRead.
func validMethodCount(sig *types.Type, fact ir.OwnershipSummary) bool {
	if fact.CountParam != 0 {
		return fact.ErrorResult && errorSignature(sig) && countInputType(sig, fact.CountParam, 2) &&
			!fact.BoundedRead && !(fact.CountAllLengths && readCountSignature(sig))
	}
	return !fact.CountAllLengths || countSignature(sig) && (fact.BoundedRead || sig.Param(0).Type.IsString())
}

func recordTemplateMethod(fn *ir.Func) bool {
	return syncRecordMethod(fn) || initializerMethod(fn) || recordAccessMethod(fn) || protocolMethod(fn) || fn.Type().Recv() != nil && (graphSignature(fn) || linkSignature(fn) || collectionSignature(fn) || collectionMethod(fn) || contextSignature(fn))
}

// methodContract reports whether the checked method directory has a
// calling convention for fn. Unwrap projections are recorded separately
// because they can describe an error without a callable method.
func methodContract(fn *ir.Func) bool {
	// Mandatory operations have no callable entry or receiver loan.
	if timerMethod(fn) || mapMethod(fn) != "" || poolMethod(fn) != "" {
		return false
	}
	return supportedMethod(fn) || methodTemplateSignature(fn) || appendSignature(fn, false) || recordTemplateMethod(fn)
}

// WriteMethodSummaries binds every supported method to the checked
// body. A zero arity is reserved for an omitted declaration. Every
// callable method has at least one argument, the receiver. For a
// method taking an interface or replacing a borrowed record, a count
// of one requests a typed body. It carries no effect bits and cannot
// be confused with the arity of a replacement, which includes at least one input
// in addition to its receiver.
func WriteMethodSummaries(w *bytes.Buffer, methods []*types.Field) {
	started := false
	var tmp [binary.MaxVarintLen64]byte
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		template := methodTemplateSignature(fn) || typecheck.Target.OwnershipTemplates[fn] && (resetMethod(fn) || recordTemplateMethod(fn))
		if !template && !methodContract(fn) && !unwrapSignature(m) {
			continue
		}
		fact, ok := typecheck.Target.OwnershipSummaries[fn]
		count := len(fn.Type().RecvParams())
		if template {
			count = 0
			if typecheck.Target.OwnershipTemplates[fn] {
				count = 1
			}
		} else if !ok && len(fn.Body) == 0 {
			count = 0
		} else if !ok || fact.AppendWriter && !validAppendWriter(fn, fact, true) || fact.ErrorResult != (errorSignature(m.Type) || socketResult(m.Type)) || (fact.FiniteRead || fact.ProgressRead) && !fact.BoundedRead || fact.BoundedRead && !readCountSignature(m.Type) ||
			!validMethodCount(m.Type, fact) ||
			fact.ElementsOnly && !sliceReceiverOnly(fn) && !(fact.ErrorResult && errorBufferMethod(m.Type)) ||
			fact.ReceiverElementsOnly && !bufferRecord(fn.Type().Recv().Type) ||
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
		if unwrapSignature(m) {
			// A field projection is independent of a callable body.
			// Zero means the body did not establish a projection.
			var field int
			if f := typecheck.Target.OwnershipUnwrap[fn]; f != nil {
				field = slices.Index(m.Type.Recv().Type.Elem().Fields(), f) + 1
				if field == 0 || f.Type != types.ErrorType {
					base.FatalfAt(fn.Pos(), "invalid Unwrap projection for %v", fn)
				}
			}
			w.Write(binary.AppendUvarint(tmp[:0], uint64(field)))
		}
		if fact.StaticReceiver {
			if template || count == 0 || !validStaticReceiver(fn, fact) {
				base.FatalfAt(fn.Pos(), "invalid static receiver for %v", fn)
			}
			w.Write(binary.AppendUvarint(tmp[:0], staticReceiverMethod))
		}
		if !template && count != 0 && fact.OwnershipWork != (ir.OwnershipWork{}) {
			w.Write(binary.AppendUvarint(tmp[:0], workMethod))
			writeWork(w, fn, fact.OwnershipWork)
		}
		if fact.ErrorMode != ir.ErrorFull {
			if !fact.ErrorResult || template || count == 0 || fact.ErrorMode > ir.ErrorPresence {
				base.FatalfAt(fn.Pos(), "invalid method error mode for %v", fn)
			}
			w.Write(binary.AppendUvarint(tmp[:0], projectedErrorMethod))
			w.WriteByte(byte(fact.ErrorMode))
		}
		if fact.CountParam != 0 {
			if template || count == 0 {
				base.FatalfAt(fn.Pos(), "invalid method count for %v", fn)
			}
			w.Write(binary.AppendUvarint(tmp[:0], countMethod))
			w.Write(binary.AppendUvarint(tmp[:0], uint64(fact.CountParam)))
		}
		if fact.SchedulesNonempty {
			if template || count == 0 || !fact.ErrorResult || fact.Schedules || !errorBufferMethod(fn.Type()) {
				base.FatalfAt(fn.Pos(), "invalid conditional scheduling effect for %v", fn)
			}
			w.Write(binary.AppendUvarint(tmp[:0], nonemptyMethod))
		}
		if template && count != 0 && recordTemplateMethod(fn) {
			w.Write(binary.AppendUvarint(tmp[:0], recordAccessTemplate))
			count = len(fn.Type().RecvParams())
		}
		w.Write(binary.AppendUvarint(tmp[:0], uint64(count)))
		if template {
			continue
		}
		if count != 0 && fact.ErrorResult {
			kind := byte(staticErrorResult)
			if fact.BoundedRead {
				kind = boundedReadResult
			}
			if fact.ElementsOnly {
				kind |= methodElementsOnly
			}
			if fact.CountAllLengths {
				kind |= methodAllLengths
			}
			if fact.Schedules {
				kind |= methodSchedules
			}
			if fact.FiniteRead {
				kind |= methodFiniteRead
			}
			if fact.ProgressRead {
				kind |= methodProgressRead
			}
			w.WriteByte(kind)
		}
		if count != 0 && fact.AppendWriter {
			w.Write(binary.AppendUvarint(tmp[:0], fact.MinLength))
			w.WriteByte(methodAppendWriter)
		} else if count != 0 && prefixCandidate(fn) {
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
		if count != 0 && bufferRecord(fn.Type().Recv().Type) {
			if fact.ReceiverElementsOnly {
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
	unwrap := make(map[*ir.Func]*types.Field)
	var templates []*ir.Func
	seen := false
	for _, m := range methods {
		fn := m.Nname.(*ir.Name).Func
		if !methodContract(fn) && !unwrapSignature(m) {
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
		if unwrapSignature(m) {
			fields := m.Type.Recv().Type.Elem().Fields()
			field, ok := summaryUint(r)
			if !ok || field > uint64(len(fields)) || field != 0 && fields[field-1].Type != types.ErrorType {
				return errors.New("invalid Unwrap field")
			}
			if field != 0 {
				unwrap[fn] = fields[field-1]
			}
		}
		params := fn.Type().RecvParams()
		count, ok := summaryUint(r)
		seen = true
		if ok && count == 0 {
			continue
		}
		if ok && count == recordAccessTemplate && recordTemplateMethod(fn) {
			if arity, ok := summaryUint(r); !ok || arity != uint64(len(params)) {
				return errors.New("invalid field transfer arity")
			}
			templates = append(templates, fn)
			continue
		}
		if methodTemplateSignature(fn) || count == 1 && resetMethod(fn) {
			if !ok || count != 1 {
				return errors.New("invalid method template")
			}
			templates = append(templates, fn)
			continue
		}
		// An error input has no callable ABI. Only a body checked in
		// the consumer can bind its text and identity to local names.
		if !supportedMethod(fn) && !appendSignature(fn, false) {
			return errors.New("method requires a checked template")
		}
		var fact ir.OwnershipSummary
		if ok && count == staticReceiverMethod {
			fact.StaticReceiver = true
			count, ok = summaryUint(r)
		}
		if ok && count == workMethod {
			fact.OwnershipWork, ok = readWork(r, len(params))
			if !ok || !validWork(fn.Type(), fact.OwnershipWork) {
				return errors.New("invalid method work estimate")
			}
			count, ok = summaryUint(r)
		}
		if ok && count == projectedErrorMethod {
			mode, err := r.ReadByte()
			if err != nil || !errorSignature(m.Type) || mode == 0 || mode > byte(ir.ErrorPresence) {
				return errors.New("invalid projected error method")
			}
			fact.ErrorMode = ir.OwnershipErrorMode(mode)
			count, ok = summaryUint(r)
		}
		if ok && count == countMethod {
			param, okParam := summaryUint(r)
			if !okParam || param == 0 || param > uint64(fn.Type().NumParams()) || !errorSignature(fn.Type()) {
				return errors.New("invalid method count parameter")
			}
			fact.CountParam = int(param)
			count, ok = summaryUint(r)
		}
		if ok && count == nonemptyMethod {
			if !errorBufferMethod(fn.Type()) {
				return errors.New("invalid conditional scheduling method")
			}
			fact.SchedulesNonempty = true
			count, ok = summaryUint(r)
		}
		if !ok || count != uint64(len(params)) {
			return errors.New("invalid method arity")
		}
		if errorSignature(fn.Type()) || socketResult(fn.Type()) {
			kind, err := r.ReadByte()
			fact.Schedules = kind&methodSchedules != 0
			if fact.Schedules && fact.SchedulesNonempty {
				return errors.New("conflicting method scheduling effects")
			}
			kind &^= methodSchedules
			if kind&methodAllLengths != 0 {
				fact.CountAllLengths = true
				kind &^= methodAllLengths
			}
			if kind&methodElementsOnly != 0 && errorBufferMethod(fn.Type()) {
				fact.ElementsOnly = true
				kind &^= methodElementsOnly
			}
			if err == nil && kind&^(methodFiniteRead|methodProgressRead) == boundedReadResult && readCountSignature(fn.Type()) {
				fact.BoundedRead = true
				fact.FiniteRead = kind&methodFiniteRead != 0
				fact.ProgressRead = kind&methodProgressRead != 0
			} else if err != nil || kind != staticErrorResult {
				return errors.New("invalid method error result")
			}
			fact.ErrorResult = true
			if !validMethodCount(fn.Type(), fact) {
				return errors.New("invalid method count bound")
			}
		}
		if appendSignature(fn, false) {
			fact.MinLength, ok = summaryUint(r)
			tag, err := r.ReadByte()
			if !ok || err != nil || tag != methodAppendWriter {
				return errors.New("invalid append method contract")
			}
			fact.AppendWriter = true
		} else if prefixCandidate(fn) {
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
		if bufferRecord(fn.Type().Recv().Type) {
			b, err := r.ReadByte()
			if err != nil || b > 1 {
				return errors.New("invalid receiver buffer capacity flag")
			}
			fact.ReceiverElementsOnly = b == 1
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
		if fact.StaticReceiver && !validStaticReceiver(fn, fact) {
			return errors.New("invalid static receiver")
		}
		if fact.AppendWriter {
			if !validAppendWriter(fn, fact, false) {
				return errors.New("invalid append method bound or access")
			}
		} else if fact.MinLength != 0 && !validPrefix(fn, fact) {
			return errors.New("invalid method slice length or word order")
		}
		facts[fn] = fact
	}
	if r.Len() != 0 || !seen {
		return errors.New("invalid method directory length")
	}
	for fn, field := range unwrap {
		saveUnwrap(typecheck.Target, fn, field)
	}
	for _, fn := range templates {
		markTemplate(typecheck.Target, fn)
	}
	for fn, fact := range facts {
		saveSummary(typecheck.Target, fn, fact)
	}
	return nil
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
)

const (
	summaryMagic          = "GoOB"
	faultMagic            = "GoOF" // common runtime panic kind
	causeMagic            = "GoOC" // matching against the verified cause
	presenceMagic         = "GoOP" // only error nilness is observable
	intervalMagic         = "GoOI" // input endpoints of a checked slice interval
	sliceResultsMagic     = "GoOE" // length and capacity facts for fresh slice results
	matchMagic            = "GoL3" // length bound with a byte equality witness
	lengthMagic           = "GoL2" // optional input length bound on a scalar result
	workMagic             = "GoOW" // optional scheduling estimate before an ordinary summary
	freshResult           = 1
	fixedSliceResult      = 2
	viewResult            = 3
	prefixResult          = 4  // scalar or void, with a slice length precondition
	stringViewResult      = 5  // substring borrowed from one string parameter
	messageResult         = 6  // fresh error carrying the input string
	rangeStringResult     = 7  // fresh string with an integer argument contract
	fallibleOwnerResult   = 8  // fresh owner on success, nil on failure
	fallibleValuesResult  = 9  // pointer-free results followed by a failure bit
	staticErrorResult     = 10 // plain results, literal text and error identity tag
	fixedRecordResult     = 11 // record split at its only initialized slice field
	appendWriterResult    = 12 // append-only function lowered to a bounded writer
	elementsResult        = 13 // slices whose spare capacity is unobservable
	dynamicViewResult     = 14 // projection with callee-checked bounds
	lengthViewResult      = 15 // dynamic projection with a bound on total trim
	comparisonResult      = 16 // equality of two static error values
	prefixOwnerResult     = 17 // fresh pointer with a slice length precondition
	strideResult          = 18 // fixed-rate slice writer
	elementsStringResult  = 19 // fresh string from capacity-independent reads
	rangeWriterResult     = 20 // bounded append with an integer argument contract
	productStringResult   = 21 // fresh string with a length times count precondition
	writeViewResult       = 22 // dynamic projection with exclusive source access
	writeLengthViewResult = 23 // bounded trim with exclusive source access
	fieldResult           = 24 // fixed subobject of the first data parameter
	rowResult             = 25 // immutable package row or nil
	ownedSliceResult      = 26 // fresh array with a dynamic length and capacity
	elementsSliceResult   = 27 // fresh array from capacity-independent reads
	fallibleSliceResult   = 28 // owned slices and copies followed by a failure bit
	elementResult         = 29 // nullable borrow of an element of the slice parameter
	boundedStringResult   = 30 // fresh string with a maximum input byte length
	textErrorResult       = 31 // strings followed by a checked error
	firstParamResult      = 32
	// The maximum allocation size on the checked linux/amd64 runtime.
	maxOwnedBytes = 1 << 48
)

func readsParam(bits []byte, i int) bool {
	return i/8 < len(bits) && bits[i/8]&(1<<uint(i%8)) != 0
}

func resultParam(fn *ir.Func) (int, bool) {
	r := typecheck.Target.OwnershipSummaries[fn].Result
	if r < firstParamResult || stringRelayType(fn.Type()) {
		return 0, false
	}
	return int(r - firstParamResult), true
}

func borrowFormal(f *types.Field) bool {
	return f.Sym != nil && !f.Sym.IsBlank() && (pointer(f.Type) || view(f.Type) || recordReceiver(f.Type) || BorrowableMapType(f.Type) || f.Type.IsString() || stringList(f.Type))
}

func concreteDeclaration(fn *ir.Func) bool {
	return fn.OClosure == nil && concreteCaller(fn)
}

// Placement and projection operate on a caller's own locals. A literal
// can own those slots before worker lifting. Its captured bindings are
// still excluded by sourceName and localRecordReceiver.
func concreteCaller(fn *ir.Func) bool {
	for fn != nil {
		if fn.Sym().Pkg != types.LocalPkg || fn.Dupok() || fn.Wrapper() || fn.Type().HasShape() || len(fn.Body) == 0 {
			return false
		}
		if fn.OClosure == nil {
			return true
		}
		// A literal nested in an instantiation shares its linker identity.
		fn = fn.ClosureParent
	}
	return false
}

func concreteBody(fn *ir.Func) bool {
	return fn.Type().Recv() == nil && concreteDeclaration(fn)
}

// A fresh pointer names one positive-sized allocation. A returned formal
// is a borrow and need not own any storage, even when its element is empty.
func validOwnedBytes(n int64) bool { return n > 0 && n <= maxOwnedBytes }

func freshPointerType(sig *types.Type) bool {
	return sig.NumResults() == 1 && pointer(sig.Result(0).Type) && validOwnedBytes(sig.Result(0).Type.Elem().Size())
}

// A shape body receives a hidden dictionary before its data arguments.
// The dictionary cannot supply the storage of a returned borrow.
func firstDataParam(fn *ir.Func) int {
	if fn.Type().HasShape() {
		return 1
	}
	return 0
}

// An instantiated factory can be emitted by more than one package.
// Each copy must be checked locally. Apart from the hidden dictionary,
// scalar inputs cannot supply an alias to a returned allocation.
func scalarFactory(fn *ir.Func) bool {
	sig := fn.Type()
	if !sig.HasShape() || sig.Recv() != nil || sig.IsVariadic() || fn.OClosure != nil || fn.Wrapper() || len(fn.Body) == 0 ||
		sig.NumParams() == 0 || sig.Param(0).Sym == nil || sig.Param(0).Sym.Name != typecheck.LocalDictName ||
		!freshPointerType(sig) || !scalar(sig.Result(0).Type.Elem()) {
		return false
	}
	for _, f := range sig.Params()[1:] {
		if !scalar(f.Type) {
			return false
		}
	}
	return true
}

func validFreshResult(sig *types.Type, readOnly []byte) bool {
	return freshPointerType(sig) || freshStringType(sig) || tupleText(sig, false, false) != nil || listResultType(sig) && !readsParam(readOnly, 0) ||
		!sig.HasShape() && cloneSignature(sig) && readsParam(readOnly, 0)
}

func recordSummaries(pkg *ir.Package, checked []*ir.Func, writes map[*ir.Name]bool, windows lengthWindows) {
	capacities := windows.capacityProofs()
	progress := make(scheduleProofs)
	fields := fieldResults(pkg, checked)
	for _, fn := range checked {
		fact := pkg.OwnershipSummaries[fn]
		if fact.Result == elementResult && !returnsElement(fn) {
			reject(fn, "cannot verify the origin of a returned element after lowering")
			continue
		}
		if fact.Result == fieldResult {
			if off, ok := fields[fn]; !ok || off != fact.FieldOffset {
				reject(fn, "cannot verify returned field after lowering")
				continue
			}
		}
		if fact.View.Dynamic {
			p, _ := fn.Type().Param(fact.View.Source).Nname.(*ir.Name)
			if p == nil || p.Curfn != fn || p.Class != ir.PPARAM {
				reject(fn, "returned slice view requires a known source")
				continue
			}
			fact.WritesView = writes[p]
		}
		borrowsString := fact.Result == stringViewResult || fact.Result == freshResult && listResultType(fn.Type())
		stringSource := firstDataParam(fn)
		if fact.Result == stringViewResult {
			stringSource = fact.View.Source
		}
		if borrowsString {
			// Validate the source effect for every checked body, including
			// instantiations that never export a summary.
			p, _ := fn.Type().Param(stringSource).Nname.(*ir.Name)
			if p == nil || writes[p] {
				reject(fn, "string view may retain its input beyond the returned borrow")
			}
		}
		// A verified assembly leaf has no parameters, results or effects.
		// Export its ordinary empty summary. Consumers still require the
		// matching machine code to pass archive and link verification.
		leaf := base.Ctxt.OwnershipAssembly != nil && fn.Body == nil && fn.Sym().Pkg == types.LocalPkg &&
			base.Ctxt.OwnershipAssembly[types.LocalPkg.Prefix+"."+fn.Sym().Name]
		if !concreteDeclaration(fn) && !scalarFactory(fn) && !leaf {
			continue
		}
		sig := fn.Type()
		params := sig.RecvParams()
		fact.ReadOnly = make([]byte, (len(params)+7)/8)
		if fact.Result < viewResult || fact.Result == ownedSliceResult || fact.Result == rowResult || fact.Result == stringViewResult || fact.View.Dynamic {
			if !fact.FrozenRow && sig.NumResults() == 1 && pointer(sig.Result(0).Type) {
				if !freshPointerType(sig) {
					reject(fn, "invalid allocation size for a fresh pointer result")
					continue
				}
				fact.Result = freshResult
			}
			for i, f := range params {
				p, ok := f.Nname.(*ir.Name)
				if i == fact.View.Source && fact.View.Dynamic {
					// The result outlives the call. Record writes separately
					// so a shared view cannot pass as a non-retaining read.
					continue
				}
				if i == stringSource && borrowsString {
					continue
				}
				if borrowFormal(f) && ok && p != nil && p.Curfn == fn && p.Class == ir.PPARAM && !writes[p] {
					fact.ReadOnly[i/8] |= 1 << uint(i%8)
				}
			}
		}
		if fact.StaticReceiver && !validStaticReceiver(fn, fact) {
			reject(fn, "initialized record method must borrow its receiver read-only")
			continue
		}
		if fact.ErrorResult {
			fact.Schedules = progress.schedules(fn)
			fact.SchedulesNonempty = !fact.Schedules && progress.schedulesNonempty(fn)
		}
		if recv := sig.Recv(); recv != nil && bufferRecord(recv.Type) {
			fact.ReceiverElementsOnly = capacities.elementsOnly(fn, 0)
		}
		if sliceReceiverOnly(fn) {
			fact.ElementsOnly = capacities.elementsOnly(fn, 0)
		} else if fact.ErrorResult && errorBufferMethod(fn.Type()) {
			fact.ElementsOnly = capacities.elementsOnly(fn, 1)
		} else if validElementsSignature(fn, fact) {
			fact.ElementsOnly = true
			for i, f := range sig.Params() {
				if f.Type.IsSlice() && !capacities.elementsOnly(fn, i) {
					fact.ElementsOnly = false
					break
				}
			}
		}
		// A pointer-key writer needs an explicit effect even if it only
		// removes entries. The call graph will fill in any retained keys.
		for i, param := range sig.Params() {
			if identityMap(param.Type) && !readsParam(fact.ReadOnly, i) {
				if fact.RetainedKeys == nil {
					fact.RetainedKeys = make(map[int][]int)
				}
				fact.RetainedKeys[i] = nil
			}
		}
		saveSummary(pkg, fn, fact)
	}
}

func saveSummary(pkg *ir.Package, fn *ir.Func, fact ir.OwnershipSummary) {
	if pkg.OwnershipSummaries == nil {
		pkg.OwnershipSummaries = make(map[*ir.Func]ir.OwnershipSummary)
	}
	pkg.OwnershipSummaries[fn] = fact
}

// WriteSummary appends to the standalone ObjFunc extension after SyncEOF.
// The export linker copies imported extensions and fingerprints their bytes.
func WriteSummary(w *bytes.Buffer, fn *ir.Func) {
	if typecheck.Target.OwnershipTemplates[fn] {
		writeTemplate(w, fn.Type().NumParams())
		return
	}
	fact, ok := typecheck.Target.OwnershipSummaries[fn]
	if !ok {
		if concreteBody(fn) {
			base.FatalfAt(fn.Pos(), "missing ownership export summary for %v", fn)
		}
		return
	}
	if fact.Frozen {
		base.ErrorfAt(fn.Pos(), 0, "ownership: table-specific helper %v cannot appear in package export data", fn.Sym())
		base.ErrorExit()
	}
	if fact.ErrorResult && !types.IsExported(fn.Sym().Name) {
		base.ErrorfAt(fn.Pos(), 0, "ownership: private error result %v cannot appear in package export data", fn.Sym())
		base.ErrorExit()
	}
	if fact.Unwinds && !validSignal(fn, fact) {
		base.ErrorfAt(fn.Pos(), 0, "ownership: panicking helper %v cannot appear in package export data", fn.Sym())
		base.ErrorExit()
	}
	if fact.Result == comparisonResult && (!comparisonSignature(fn.Type()) || !allZero(fact.ReadOnly)) {
		base.FatalfAt(fn.Pos(), "invalid error comparison summary for %v", fn)
	}
	if fact.Result == messageResult && (!messageSignature(fn.Type()) || readsParam(fact.ReadOnly, 0)) {
		base.FatalfAt(fn.Pos(), "invalid error message summary for %v", fn)
	}
	if fact.Result == stringViewResult && (fn.Type().HasShape() || !validStringView(fn, fact) || readsParam(fact.ReadOnly, fact.View.Source)) {
		base.FatalfAt(fn.Pos(), "invalid string view summary for %v", fn)
	}
	if fact.Result == ownedSliceResult && !ownedSliceSignature(fn) {
		base.FatalfAt(fn.Pos(), "invalid fresh slice summary for %v", fn)
	}
	if fact.Result == elementResult && (elementParam(fn) < 0 || !allZero(fact.ReadOnly)) {
		base.FatalfAt(fn.Pos(), "invalid element result summary for %v", fn)
	}
	if fact.Result == rowResult && !rowLookupSignature(fn) {
		base.FatalfAt(fn.Pos(), "invalid record lookup summary for %v", fn)
	}
	if fact.Result == freshResult && !validFreshResult(fn.Type(), fact.ReadOnly) {
		base.FatalfAt(fn.Pos(), "invalid fresh ownership summary for %v", fn)
	}
	if len(fact.ReadOnly) != (fn.Type().NumParams()+7)/8 {
		base.FatalfAt(fn.Pos(), "invalid ownership export bitmap length for %v", fn)
	}
	if fact.Result >= firstParamResult && !stringRelayType(fn.Type()) && !types.IsExported(fn.Sym().Name) {
		base.ErrorfAt(fn.Pos(), 0, "ownership: private pointer relay %v cannot appear in package export data", fn.Sym())
		base.ErrorExit()
	}
	var header [2 * binary.MaxVarintLen64]byte
	if fact.ErrorMode != ir.ErrorFull {
		if !fact.ErrorResult || fact.ErrorMode > ir.ErrorPresence || fn.Type().Recv() != nil {
			base.FatalfAt(fn.Pos(), "invalid presence-only error result for %v", fn)
		}
		if fact.ErrorMode == ir.ErrorMatch {
			w.WriteString(causeMagic)
		} else {
			w.WriteString(presenceMagic)
		}
	}
	if bounds := fact.View.Window; bounds != [2]int{} {
		if fact.Result != viewResult || !validInterval(fn, fact.View) || fact.ErrorResult {
			base.FatalfAt(fn.Pos(), "invalid input interval for %v", fn)
		}
		w.WriteString(intervalMagic)
		data := binary.AppendUvarint(header[:0], uint64(bounds[0]))
		w.Write(binary.AppendUvarint(data, uint64(bounds[1])))
	}
	if len(fact.SliceResults) != 0 {
		if !validSliceResults(fn.Type(), fact) {
			base.FatalfAt(fn.Pos(), "invalid slice result contract for %v", fn)
		}
		w.WriteString(sliceResultsMagic)
		w.Write(binary.AppendUvarint(header[:0], uint64(len(fact.SliceResults))))
		for _, result := range fact.SliceResults {
			bits := uint64(result.LengthParam) << 1
			if result.ExplicitCap {
				bits |= 1
			}
			w.Write(binary.AppendUvarint(header[:0], bits))
		}
	}
	if b := fact.Length; b != nil && !fact.Unwinds && !fact.ErrorResult && !fact.AppendWriter && fact.Result == 0 && lengthSignature(fn.Type(), b) {
		if b.MatchByte != 0 {
			w.WriteString(matchMagic)
			w.Write(binary.AppendUvarint(header[:0], uint64(b.MatchByte)))
		} else {
			w.WriteString(lengthMagic)
		}
		data := binary.AppendUvarint(header[:0], uint64(b.Param+1))
		component := uint64(b.Result) << 4
		if b.Nonnegative {
			component |= 1
		}
		if b.Strict {
			component |= 2
		}
		if b.Progress {
			component |= 4
		}
		if b.OnePast {
			component |= 8
		}
		w.Write(binary.AppendUvarint(data, component))
	}
	if fact.OwnershipWork != (ir.OwnershipWork{}) {
		w.WriteString(workMagic)
		writeWork(w, fn, fact.OwnershipWork)
	}
	if fact.RuntimeFault != 0 {
		if !fact.Unwinds || int(fact.RuntimeFault) >= len(faultMessages) {
			base.FatalfAt(fn.Pos(), "invalid runtime panic effect for %v", fn)
		}
		w.WriteString(faultMagic)
		w.WriteByte(fact.RuntimeFault)
	}
	w.WriteString(summaryMagic)
	w.WriteByte(objabi.OwnershipVersion)
	data := binary.AppendUvarint(header[:0], uint64(fn.Type().NumParams()))
	if fact.ErrorResult {
		valid := fact.Result == 0 && checkedErrorSignature(fn.Type()) && validCountParam(fn.Type(), fact.CountParam, 3)
		if fact.Result == viewResult {
			valid = !fn.Type().HasShape() && fact.View.Dynamic && !fact.ElementsOnly && fact.CountParam == 0 && errorViewType(fn.Type(), true) != nil
		}
		if fact.Result == ownedSliceResult {
			valid = ownedSliceSignature(fn) && fact.CountParam == 0 && !fact.View.Dynamic
		}
		if fact.Result == stringViewResult {
			valid = !fact.Unwinds && !fact.ElementsOnly && fact.CountParam == 0 && !fact.View.Dynamic
		}
		if fact.Result == freshResult {
			valid = tupleText(fn.Type(), true, true) != nil && !fact.Unwinds && fact.CountParam == 0 && !fact.View.Dynamic
		}
		if fact.Unwinds && fact.Result == 0 {
			valid = staticErrorSignal(fn, fact)
		}
		if !valid || fact.Unwinds && !failureBit(fn.Type()) || fact.MinLength != 0 {
			base.FatalfAt(fn.Pos(), "invalid checked error signature for %v", fn)
		}
		if fact.ElementsOnly && !validElementsSignature(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid slice capacity summary for %v", fn)
		}
		tag := uint64(staticErrorResult)
		if fact.Result == freshResult || fact.Result == stringViewResult {
			tag = textErrorResult
		}
		data = binary.AppendUvarint(data, tag)
		data = append(data, errorEffects(fact))
		if fact.Result == stringViewResult {
			data = binary.AppendUvarint(data, uint64(fact.View.Source))
		} else if fact.View.Dynamic {
			data = appendViewSource(data, fact)
		}
		if fact.CountParam != 0 {
			data = binary.AppendUvarint(data, uint64(fact.CountParam))
		}
	} else if fact.SliceField != 0 {
		if fact.Result != fixedSliceResult || fact.Unwinds || !types.IsExported(fn.Sym().Name) {
			base.ErrorfAt(fn.Pos(), 0, "ownership: cannot export split record factory %v", fn.Sym())
			base.ErrorExit()
		}
		data = binary.AppendUvarint(data, fixedRecordResult)
		data = binary.AppendUvarint(data, fact.SliceField)
	} else if fact.Unwinds {
		switch {
		case fact.Result == ownedSliceResult && failureBit(fn.Type()):
			data = binary.AppendUvarint(data, fallibleSliceResult)
		case fact.Result == freshResult && freshPointerType(fn.Type()):
			data = binary.AppendUvarint(data, fallibleOwnerResult)
		case fact.Result == 0 && fn.Type().NumResults() != 0 && fn.Type().Result(fn.Type().NumResults()-1).Type == types.Types[types.TBOOL]:
			data = binary.AppendUvarint(data, fallibleValuesResult)
		default:
			base.FatalfAt(fn.Pos(), "invalid failure result for %v", fn)
		}
	} else if fact.AppendWriter {
		if !validAppendWriter(fn, fact, true) {
			base.FatalfAt(fn.Pos(), "invalid append writer for %v", fn)
		}
		if fact.IntRange != nil {
			data = binary.AppendUvarint(data, rangeWriterResult)
			data = appendRange(data, fact.IntRange)
		} else {
			data = binary.AppendUvarint(data, appendWriterResult)
		}
		data = binary.AppendUvarint(data, fact.MinLength)
	} else if r := fact.IntRange; r != nil {
		if !validRange(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid argument range for %v", fn)
		}
		if r.StringBytes {
			data = binary.AppendUvarint(data, boundedStringResult)
			data = binary.AppendUvarint(data, uint64(r.Param))
			data = binary.AppendUvarint(data, uint64(r.High))
		} else if r.Length != 0 {
			data = binary.AppendUvarint(data, productStringResult)
			data = binary.AppendUvarint(data, uint64(r.Param))
			data = binary.AppendUvarint(data, uint64(r.Length-1))
		} else {
			data = binary.AppendUvarint(data, rangeStringResult)
			data = appendRange(data, r)
		}
	} else if fact.ElementsOnly {
		if !validElementsSignature(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid slice capacity summary for %v", fn)
		}
		switch fact.Result {
		case freshResult:
			data = binary.AppendUvarint(data, elementsStringResult)
		case ownedSliceResult:
			data = binary.AppendUvarint(data, elementsSliceResult)
		default:
			data = binary.AppendUvarint(data, elementsResult)
		}
	} else if fact.Stride != 0 {
		if !validStride(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid writer stride for %v", fn)
		}
		data = binary.AppendUvarint(data, strideResult)
		data = binary.AppendUvarint(data, fact.Stride)
	} else if fact.MinLength != 0 {
		if fact.Result != 0 && fact.Result != freshResult || !validPrefix(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid length contract for %v", fn)
		}
		kind := uint64(prefixResult)
		if fact.Result == freshResult {
			kind = prefixOwnerResult
		}
		data = binary.AppendUvarint(data, kind)
		data = binary.AppendUvarint(data, fact.MinLength)
		data = append(data, fact.WordOrder)
	} else if fact.Result == stringViewResult {
		data = binary.AppendUvarint(data, stringViewResult)
		data = binary.AppendUvarint(data, uint64(fact.View.Source))
	} else if fact.View.Dynamic {
		kind := uint64(dynamicViewResult)
		switch {
		case fact.WritesView && fact.View.BoundedTrim:
			kind = writeLengthViewResult
		case fact.WritesView:
			kind = writeViewResult
		case fact.View.BoundedTrim:
			kind = lengthViewResult
		}
		data = binary.AppendUvarint(data, kind)
		data = appendViewSource(data, fact)
		if fact.View.BoundedTrim {
			data = binary.AppendUvarint(data, uint64(fact.View.MaxTrim))
		}
	} else {
		data = binary.AppendUvarint(data, fact.Result)
	}
	w.Write(data)
	if fact.Result == fieldResult {
		if !exportableGetter(fn) || !validFieldResult(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid ownership field result for %v", fn)
		}
		w.Write(binary.AppendUvarint(header[:0], fact.FieldOffset))
	}
	if fact.Result == viewResult {
		if fn.Wrapper() || fn.Type().HasShape() || !viewSignature(fn, fact.View) || fact.View.BoundedTrim && fn.Type().NumResults() != 1 || !validView(fact.View) || readsParam(fact.ReadOnly, fact.View.Source) {
			base.FatalfAt(fn.Pos(), "invalid slice view summary for %v", fn)
		}
		if !fact.View.Dynamic {
			w.Write(appendView(nil, fact.View))
		}
	}
	if fact.Result == fixedSliceResult {
		if _, pending := typecheck.Target.OwnershipFixedLengths[fn]; pending || !validFixedSummary(fn, fact) {
			base.FatalfAt(fn.Pos(), "invalid verified slice summary for %v", fn)
		}
		data = binary.AppendUvarint(header[:0], fact.SliceCap)
		data = binary.AppendUvarint(data, fact.ElemBytes)
		data = binary.AppendUvarint(data, fact.SliceLen)
		w.Write(data)
	}
	w.Write(fact.ReadOnly)
	if len(fact.RetainedKeys) != 0 {
		if !validKeySummary(fn.Type(), &fact) {
			base.FatalfAt(fn.Pos(), "invalid pointer-key map effects for %v", fn)
		}
		w.Write(appendKeySummary(nil, fact.RetainedKeys))
	}
}

// ReadSummary installs a proof only after validating the entire record. A
// direct caller requires a proof even when all values are scalar.
func ReadSummary(r *strings.Reader, fn *ir.Func) error {
	if ok, err := readTemplate(r, fn.Type().NumParams()); ok || err != nil {
		if err != nil {
			return err
		}
		if !interfaceTemplate(fn) && !graphSignature(fn) && !contextSignature(fn) && !launchSignature(fn) && !sliceUpdateSignature(fn) && !pathSignature(fn) && !collectionSignature(fn) && !linkSignature(fn) && !recordFactorySignature(fn) && !recordTransferSignature(fn) && !initializedRecordSignature(fn) && !interfaceFactorySignature(fn) && !closureFactorySignature(fn) && CallbackIndex(fn) < 0 {
			return errors.New("invalid interface template signature")
		}
		markTemplate(typecheck.Target, fn)
		return nil
	}
	sig := fn.Type()
	fact, err := readSummary(r, sig.NumParams())
	if err != nil || fact == nil {
		return err
	}
	if !validWork(sig, fact.OwnershipWork) {
		return errors.New("invalid scheduling input")
	}
	if len(fact.SliceResults) != 0 && !validSliceResults(sig, *fact) {
		return errors.New("invalid slice result contract")
	}
	if fact.Length != nil && (fact.Unwinds || fact.ErrorResult || fact.Result != 0 || fact.AppendWriter || !lengthSignature(sig, fact.Length)) {
		return errors.New("invalid integer length bound")
	}
	if fact.AppendWriter {
		if len(fact.RetainedKeys) != 0 || !validAppendWriter(fn, *fact, false) {
			return errors.New("invalid append writer signature")
		}
		saveSummary(typecheck.Target, fn, *fact)
		return nil
	}
	if fact.Stride != 0 && !validStride(fn, *fact) {
		return errors.New("invalid fixed-rate writer signature")
	}
	if fact.ElementsOnly && !validElementsSignature(fn, *fact) {
		return errors.New("invalid slice capacity signature")
	}
	validResult := fact.Result == 0 && copyResults(sig)
	if fact.ErrorResult {
		validResult = errorSignature(sig) && validCountParam(sig, fact.CountParam, 2)
		if fact.Result == stringViewResult {
			validResult = errorStringView(sig, fact.View.Source, false) && !readsParam(fact.ReadOnly, fact.View.Source)
		}
		if fact.Result == freshResult {
			validResult = tupleText(sig, true, false) != nil
		}
		if socketResult(sig) {
			var want uint64
			if sig.Recv() == nil {
				for _, f := range sig.Results() {
					if f.Type.IsString() {
						want = freshResult
					}
				}
			}
			validResult = fact.Result == want && fact.CountParam == 0 && fact.ErrorMode == ir.ErrorFull
		}
		if fact.View.Dynamic {
			validResult = !sig.HasShape() && !fn.Wrapper() && viewSignatureFor(fn, fact.View, errorViewType(sig, false)) && !readsParam(fact.ReadOnly, fact.View.Source)
		}
		if fact.Result == ownedSliceResult {
			validResult = !sig.HasShape() && validOwnedSliceSignature(fn, *fact, false)
		}
		validResult = validResult && (fact.ErrorMode == ir.ErrorFull || sig.Recv() == nil) && types.IsExported(fn.Sym().Name) && fn.Sym().Linkname == ""
	} else if fact.Result == elementResult {
		validResult = elementParam(fn) >= 0 && allZero(fact.ReadOnly)
	} else if fact.Result == rowResult {
		validResult = rowLookupSignature(fn)
	} else if fact.Result == fieldResult {
		validResult = exportableGetter(fn) && validFieldResult(fn, *fact)
	} else if fact.Result == comparisonResult {
		validResult = comparisonSignature(sig) && fn.Sym().Linkname == "" && allZero(fact.ReadOnly)
	} else if fact.Result == messageResult {
		validResult = messageSignature(sig) && !readsParam(fact.ReadOnly, 0)
	} else if fact.Result == viewResult {
		validResult = !fn.Wrapper() && !sig.HasShape() && viewSignature(fn, fact.View) && (!fact.View.BoundedTrim || sig.NumResults() == 1) && !readsParam(fact.ReadOnly, fact.View.Source)
	} else if fact.Result == stringViewResult {
		validResult = stringViewType(sig, fact.View.Source) && !readsParam(fact.ReadOnly, fact.View.Source)
	} else if fact.SliceField != 0 {
		f := factoryField(fn, fact.SliceField)
		validResult = f != nil && types.IsExported(fn.Sym().Name) && fn.Sym().Linkname == "" &&
			uint64(f.Type.Elem().Size()) == fact.ElemBytes
	} else if fact.Result == ownedSliceResult {
		validResult = !sig.HasShape() && ownedSliceSignature(fn)
	} else if fact.Result == fixedSliceResult {
		validResult = validFixedSummary(fn, *fact)
	} else if fact.Result == freshResult {
		validResult = validFreshResult(sig, fact.ReadOnly)
	} else if fact.Result != 0 {
		validResult = sig.NumResults() == 1 && (pointer(sig.Result(0).Type) || stringRelayType(sig))
	}
	if !validResult || fact.Unwinds && !validSignal(fn, *fact) || fact.IntRange != nil && !validRange(fn, *fact) || fact.MinLength != 0 && !validPrefix(fn, *fact) {
		return errors.New("result kind does not match signature")
	}
	if fact.Result >= firstParamResult {
		i := int(fact.Result - firstParamResult)
		f := sig.Param(i)
		if !types.IsExported(fn.Sym().Name) && !stringRelayType(sig) || sig.Result(0).Sym != nil || !borrowFormal(f) ||
			!types.Identical(f.Type, sig.Result(0).Type) || readsParam(fact.ReadOnly, i) {
			return errors.New("invalid returned formal")
		}
	}
	for i, f := range sig.Params() {
		if f.Type.IsMap() && (!BorrowableMapType(f.Type) || !borrowFormal(f)) {
			return errors.New("invalid map parameter")
		}
		if readsParam(fact.ReadOnly, i) && !borrowFormal(f) {
			return errors.New("ineligible formal")
		}
	}
	if !validKeySummary(sig, fact) {
		return errors.New("invalid pointer-key map effects")
	}
	saveSummary(typecheck.Target, fn, *fact)
	return nil
}

func appendRange(buf []byte, r *ir.OwnershipRange) []byte {
	buf = binary.AppendUvarint(buf, uint64(r.Param))
	buf = binary.AppendUvarint(buf, uint64(r.Low))
	return binary.AppendUvarint(buf, uint64(r.High))
}

// Shift the optional bounds by one so zero denotes an omitted index.
func appendView(buf []byte, v ir.OwnershipView) []byte {
	buf = binary.AppendUvarint(buf, uint64(v.Low))
	buf = binary.AppendUvarint(buf, uint64(v.High+1))
	return binary.AppendUvarint(buf, uint64(v.Max+1))
}

// Work hints use the same parameter numbering in function and method
// summaries. A malformed hint must invalidate the whole record.
func writeWork(w *bytes.Buffer, fn *ir.Func, work ir.OwnershipWork) {
	if !validWork(fn.Type(), work) {
		base.FatalfAt(fn.Pos(), "invalid work estimate for %v", fn)
	}
	var buf [3 * binary.MaxVarintLen64]byte
	b := binary.AppendUvarint(buf[:0], uint64(work.Work))
	b = binary.AppendUvarint(b, uint64(work.WorkParam))
	if work.WorkParam != 0 {
		b = binary.AppendUvarint(b, uint64(work.WorkScale))
	}
	w.Write(b)
}

func readWork(r *strings.Reader, arity int) (ir.OwnershipWork, bool) {
	fixed, ok := summaryUint(r)
	if !ok || fixed > parallelWork {
		return ir.OwnershipWork{}, false
	}
	param, ok := summaryUint(r)
	if !ok || param > uint64(arity) || param == 0 && fixed == 0 {
		return ir.OwnershipWork{}, false
	}
	work := ir.OwnershipWork{Work: uint32(fixed), WorkParam: int(param)}
	if param != 0 {
		scale, ok := summaryUint(r)
		if !ok || scale == 0 || scale > parallelWork {
			return ir.OwnershipWork{}, false
		}
		work.WorkScale = uint32(scale)
	}
	return work, true
}

func summaryUint(r *strings.Reader) (uint64, bool) {
	before := r.Len()
	v, err := binary.ReadUvarint(r)
	var buf [binary.MaxVarintLen64]byte
	return v, err == nil && binary.PutUvarint(buf[:], v) == before-r.Len()
}

// A dynamic result names a parameter. The low bit records
// whether only the result can reveal its spare capacity.
func appendViewSource(data []byte, fact ir.OwnershipSummary) []byte {
	source := uint64(fact.View.Source) << 1
	if fact.ViewWithinLen {
		source |= 1
	}
	return binary.AppendUvarint(data, source)
}

func readViewSource(r *strings.Reader, arity int, fact *ir.OwnershipSummary) error {
	source, ok := summaryUint(r)
	if !ok || source>>1 >= uint64(arity) {
		return errors.New("invalid view source")
	}
	fact.ViewWithinLen = source&1 != 0
	fact.View.Source = int(source >> 1)
	fact.View.Dynamic = true
	fact.Result = viewResult
	return nil
}

// Error results describe independent properties of the call. None
// implies that the argument is read-only or that the stream ends.
const (
	errorElements byte = 1 << iota
	errorSchedules
	errorCount
	errorView
	errorViewWrite
	errorNonnegative
	errorOwnedSlice
	errorUnwinds
)

func errorEffects(fact ir.OwnershipSummary) byte {
	var flags byte
	if fact.Result == ownedSliceResult {
		flags |= errorOwnedSlice
	}
	if fact.Unwinds {
		flags |= errorUnwinds
	}
	if fact.ElementsOnly {
		flags |= errorElements
	}
	if fact.Schedules {
		flags |= errorSchedules
	}
	if fact.CountParam != 0 {
		flags |= errorCount
		if fact.CountAllLengths {
			flags |= errorNonnegative
		}
	}
	if fact.View.Dynamic || fact.Result == stringViewResult {
		flags |= errorView
		if fact.WritesView {
			flags |= errorViewWrite
		}
	}
	return flags
}

func readSummary(r *strings.Reader, arity int) (*ir.OwnershipSummary, error) {
	var magic [len(summaryMagic)]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return nil, nil
	}
	mode := ir.ErrorFull
	switch string(magic[:]) {
	case presenceMagic:
		mode = ir.ErrorPresence
	case causeMagic:
		mode = ir.ErrorMatch
	}
	if mode != ir.ErrorFull {
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	var bounds [2]int
	if string(magic[:]) == intervalMagic {
		lo, a := summaryUint(r)
		hi, b := summaryUint(r)
		if !a || !b || lo == 0 || hi == 0 || lo > uint64(arity) || hi > uint64(arity) || lo == hi {
			return nil, errors.New("invalid slice interval")
		}
		bounds = [2]int{int(lo), int(hi)}
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	var results []ir.OwnershipSliceResult
	if string(magic[:]) == sliceResultsMagic {
		n, ok := summaryUint(r)
		if !ok || n == 0 || n > uint64(r.Len()) {
			return nil, errors.New("invalid slice result count")
		}
		results = make([]ir.OwnershipSliceResult, n)
		found := false
		for i := range results {
			source, ok := summaryUint(r)
			if !ok || source>>1 > uint64(arity) {
				return nil, errors.New("invalid slice length parameter")
			}
			results[i] = ir.OwnershipSliceResult{LengthParam: int(source >> 1), ExplicitCap: source&1 != 0}
			found = found || source != 0
		}
		if !found {
			return nil, errors.New("empty slice result contract")
		}
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	var length *ir.OwnershipLength
	if string(magic[:]) == lengthMagic || string(magic[:]) == matchMagic {
		var match uint64
		if string(magic[:]) == matchMagic {
			var ok bool
			match, ok = summaryUint(r)
			if !ok || match == 0 || match > uint64(arity) {
				return nil, errors.New("invalid byte match parameter")
			}
		}
		n, ok := summaryUint(r)
		if !ok || n == 0 || n > uint64(arity) {
			return nil, errors.New("invalid length parameter")
		}
		component, ok := summaryUint(r)
		if !ok || component>>4 > uint64(^uint(0)>>1) {
			return nil, errors.New("invalid length result")
		}
		length = &ir.OwnershipLength{
			MatchByte: int(match), Param: int(n) - 1, Result: int(component >> 4),
			Nonnegative: component&1 != 0,
			Strict:      component&2 != 0,
			Progress:    component&4 != 0,
			OnePast:     component&8 != 0,
		}
		if length.OnePast && (!length.Strict || length.Nonnegative) {
			return nil, errors.New("invalid search index bound")
		}
		if length.Progress && !length.Nonnegative {
			return nil, errors.New("invalid length progress bound")
		}
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	var work ir.OwnershipWork
	if string(magic[:]) == workMagic {
		var ok bool
		work, ok = readWork(r, arity)
		if !ok {
			return nil, errors.New("invalid work estimate")
		}
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	var fault byte
	if string(magic[:]) == faultMagic {
		v, err := r.ReadByte()
		if err != nil || v == 0 || int(v) >= len(faultMessages) {
			return nil, errors.New("invalid runtime panic effect")
		}
		fault = v
		if _, err := io.ReadFull(r, magic[:]); err != nil {
			return nil, err
		}
	}
	if string(magic[:]) != summaryMagic {
		if fault != 0 || mode != ir.ErrorFull || bounds != [2]int{} || work != (ir.OwnershipWork{}) {
			return nil, errors.New("missing ownership summary")
		}
		return nil, nil
	}
	version, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if version != objabi.OwnershipVersion {
		return nil, nil
	}
	count, ok := summaryUint(r)
	if !ok || count != uint64(arity) {
		return nil, errors.New("invalid formal count")
	}
	result, ok := summaryUint(r)
	if !ok || result >= firstParamResult && result-firstParamResult >= count {
		return nil, errors.New("invalid result ordinal")
	}
	fact := ir.OwnershipSummary{Result: result, OwnershipWork: work, Length: length, SliceResults: results}
	if result == fieldResult {
		offset, ok := summaryUint(r)
		if !ok || count != 1 || offset >= maxOwnedBytes {
			return nil, errors.New("invalid field result offset")
		}
		fact.FieldOffset = offset
	}
	if result == staticErrorResult || result == textErrorResult {
		flags, err := r.ReadByte()
		if err != nil || arity == 0 && flags&errorElements != 0 {
			return nil, errors.New("invalid error result effects")
		}
		fact.Result = 0
		if result == textErrorResult {
			if flags & ^(errorElements|errorSchedules|errorView) != 0 {
				return nil, errors.New("conflicting text ownership effects")
			}
			fact.Result = freshResult
		}
		fact.ErrorResult = true
		fact.ElementsOnly = flags&errorElements != 0
		fact.Schedules = flags&errorSchedules != 0
		if flags&errorUnwinds != 0 {
			if flags&^(errorSchedules|errorUnwinds|errorOwnedSlice) != 0 {
				return nil, errors.New("invalid error failure convention")
			}
			fact.Unwinds = true
		}
		if flags&errorOwnedSlice != 0 {
			if flags&(errorView|errorCount) != 0 {
				return nil, errors.New("conflicting slice ownership effects")
			}
			fact.Result = ownedSliceResult
		}
		if flags&errorView != 0 {
			if flags&(errorElements|errorCount) != 0 {
				return nil, errors.New("conflicting error result effects")
			}
			if result == textErrorResult {
				source, ok := summaryUint(r)
				if !ok || source >= uint64(arity) {
					return nil, errors.New("invalid string view source")
				}
				fact.Result = stringViewResult
				fact.View.Source = int(source)
			} else if err := readViewSource(r, arity, &fact); err != nil {
				return nil, err
			}
			fact.WritesView = flags&errorViewWrite != 0
		} else if flags&errorViewWrite != 0 {
			return nil, errors.New("missing error view source")
		}
		if flags&errorCount != 0 {
			param, ok := summaryUint(r)
			if !ok || param == 0 || param > count {
				return nil, errors.New("invalid count parameter")
			}
			fact.CountParam = int(param)
			fact.CountAllLengths = flags&errorNonnegative != 0
		} else if flags&errorNonnegative != 0 {
			return nil, errors.New("missing count parameter")
		}
	}
	if result == fallibleValuesResult {
		fact.Result = 0
		fact.Unwinds = true
	}
	if result == fallibleSliceResult {
		fact.Result = ownedSliceResult
		fact.Unwinds = true
	}
	if result == fallibleOwnerResult {
		fact.Result = freshResult
		fact.Unwinds = true
	}
	if result == boundedStringResult {
		i, okI := summaryUint(r)
		hi, okHigh := summaryUint(r)
		if !okI || !okHigh || i >= count || hi >= maxOwnedBytes {
			return nil, errors.New("invalid string byte limit")
		}
		fact.Result = freshResult
		fact.IntRange = &ir.OwnershipRange{Param: int(i), High: int64(hi), StringBytes: true}
	}
	if result == productStringResult {
		n, okN := summaryUint(r)
		s, okS := summaryUint(r)
		if !okN || !okS || n >= count || s >= count || n == s {
			return nil, errors.New("invalid length product parameters")
		}
		fact.Result = freshResult
		fact.IntRange = productRange(int(n), int(s))
	}
	if result == rangeStringResult || result == rangeWriterResult {
		i, okI := summaryUint(r)
		lo, okLow := summaryUint(r)
		hi, okHigh := summaryUint(r)
		if !okI || !okLow || !okHigh || i >= count || lo == 0 || lo > hi || int64(hi) < 0 {
			return nil, errors.New("invalid integer parameter interval")
		}
		if result == rangeStringResult {
			fact.Result = freshResult
		}
		fact.IntRange = &ir.OwnershipRange{Param: int(i), Low: int64(lo), High: int64(hi)}
	}
	if result == elementsResult || result == elementsStringResult || result == elementsSliceResult {
		if arity == 0 {
			return nil, errors.New("missing slice argument")
		}
		fact.Result = 0
		switch result {
		case elementsStringResult:
			fact.Result = freshResult
		case elementsSliceResult:
			fact.Result = ownedSliceResult
		}
		fact.ElementsOnly = true
	}
	if result == strideResult {
		n, ok := summaryUint(r)
		if !ok || arity != 2 || n < 2 || n > maxStride {
			return nil, errors.New("invalid writer stride")
		}
		fact.Result = 0
		fact.Stride = n
	}
	if result == appendWriterResult || result == rangeWriterResult {
		n, ok := summaryUint(r)
		if !ok || arity == 0 || n == 0 || n > maxAppendWidth {
			return nil, errors.New("invalid append writer width")
		}
		fact.Result = 0
		fact.AppendWriter = true
		fact.MinLength = n
	}
	if result == prefixResult || result == prefixOwnerResult {
		n, ok := summaryUint(r)
		if !ok || arity == 0 || n == 0 || n > maxOwnedBytes {
			return nil, errors.New("invalid minimum slice length")
		}
		fact.Result = 0
		fact.MinLength = n
		order, err := r.ReadByte()
		if result == prefixOwnerResult {
			fact.Result = freshResult
		}
		if err != nil || order > bigEndian || result == prefixOwnerResult && order != 0 {
			return nil, errors.New("invalid word order")
		}
		fact.WordOrder = order
	}
	switch result {
	case stringViewResult:
		source, ok := summaryUint(r)
		if !ok || source >= uint64(arity) {
			return nil, errors.New("invalid view source")
		}
		fact.View.Source = int(source)
	case dynamicViewResult, lengthViewResult, writeViewResult, writeLengthViewResult:
		if err := readViewSource(r, arity, &fact); err != nil {
			return nil, err
		}
		fact.View.BoundedTrim = result == lengthViewResult || result == writeLengthViewResult
		fact.WritesView = result == writeViewResult || result == writeLengthViewResult
		if fact.View.BoundedTrim {
			trim, ok := summaryUint(r)
			if !ok || trim > maxOwnedBytes {
				return nil, errors.New("invalid slice view trim")
			}
			fact.View.MaxTrim = int64(trim)
		}
	}
	if result == viewResult {
		low, okLow := summaryUint(r)
		high, okHigh := summaryUint(r)
		limit, okMax := summaryUint(r)
		v := ir.OwnershipView{Low: int64(low), High: int64(high) - 1, Max: int64(limit) - 1}
		if arity != 1 || !okLow || !okHigh || !okMax || !validView(v) {
			return nil, errors.New("invalid slice view bounds")
		}
		fact.View = v
	}
	if result == fixedRecordResult {
		fact.Result = fixedSliceResult
		fact.SliceField, ok = summaryUint(r)
		if !ok || fact.SliceField == 0 {
			return nil, errors.New("invalid record field")
		}
	}
	if fact.Result == fixedSliceResult {
		fact.SliceCap, ok = summaryUint(r)
		if !ok {
			return nil, errors.New("invalid slice capacity")
		}
		fact.ElemBytes, ok = summaryUint(r)
		if !ok || !validFixedSize(fact.SliceCap, fact.ElemBytes) {
			return nil, errors.New("invalid slice allocation size")
		}
		fact.SliceLen, ok = summaryUint(r)
		if !ok || fact.SliceLen > fact.SliceCap {
			return nil, errors.New("invalid slice length")
		}
	}
	n := (arity + 7) / 8
	// A key extension requires a parameter and at least three bytes
	// for the row count, first map index and its key count.
	if r.Len() != n && (arity == 0 || r.Len() < n+3) {
		return nil, errors.New("invalid bitmap length")
	}
	bits, err := readBitmap(r, arity)
	if err != nil {
		return nil, err
	}
	if bounds != [2]int{} {
		if fact.Result != viewResult || !fact.View.Dynamic || fact.ErrorResult || bounds[0] == fact.View.Source+1 || bounds[1] == fact.View.Source+1 {
			return nil, errors.New("invalid interval source")
		}
		fact.View.Window = bounds
	}
	if mode != ir.ErrorFull && !fact.ErrorResult {
		return nil, errors.New("missing error result")
	}
	if fault != 0 && !fact.Unwinds {
		return nil, errors.New("runtime panic effect without failure result")
	}
	fact.RuntimeFault = fault
	fact.ErrorMode = mode
	fact.ReadOnly = bits
	fact.RetainedKeys, err = readKeySummary(r, arity)
	if err != nil {
		return nil, err
	}
	return &fact, nil
}

func readBitmap(r *strings.Reader, arity int) ([]byte, error) {
	n := (arity + 7) / 8
	bits := make([]byte, n)
	if _, err := io.ReadFull(r, bits); err != nil {
		return nil, err
	}
	if arity%8 != 0 && bits[n-1]>>uint(arity%8) != 0 {
		return nil, errors.New("invalid bitmap")
	}
	return bits, nil
}

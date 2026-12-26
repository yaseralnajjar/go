// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
	"cmd/internal/src"
)

func trailer(arity int, result uint64, mask []byte) string {
	data := append([]byte(summaryMagic), objabi.OwnershipVersion)
	data = binary.AppendUvarint(data, uint64(arity))
	data = binary.AppendUvarint(data, result)
	return string(append(data, mask...))
}

// Helpers appended during lowering have no entry in the write-effect graph.
// Absence of a write is evidence for a checked body only.
func TestSummaryCheckedBodies(t *testing.T) {
	frame := types.NewPtr(types.NewStruct(nil))
	makeFunc := func(name string) *ir.Func {
		param := types.NewField(src.NoXPos, &types.Sym{Name: "frame", Pkg: types.LocalPkg}, frame)
		fn := ir.NewFunc(src.NoXPos, src.NoXPos, &types.Sym{Name: name, Pkg: types.LocalPkg}, types.NewSignature(nil, []*types.Field{param}, nil))
		fn.DeclareParams(true)
		fn.Body = ir.Nodes{ir.NewReturnStmt(src.NoXPos, nil)}
		return fn
	}
	reader, writer, drain := makeFunc("read"), makeFunc("write"), makeFunc(".ownershipDefer2")
	checked := []*ir.Func{reader, writer}
	pkg := ir.NewPackage(true)
	pkg.Funcs = append(checked, drain)
	recordSummaries(pkg, checked, map[*ir.Name]bool{writer.Dcl[0]: true}, nil)
	if len(pkg.OwnershipSummaries) != 2 || !readsParam(pkg.OwnershipSummaries[reader].ReadOnly, 0) || readsParam(pkg.OwnershipSummaries[writer].ReadOnly, 0) {
		t.Fatalf("want a read-only summary for the checked reader alone")
	}
}

func TestSummary(t *testing.T) {
	prefix := summaryMagic + string([]byte{objabi.OwnershipVersion})
	for _, arity := range []int{1, 7, 8, 9, 16, 17, 127, 128, 129} {
		mask := make([]byte, (arity+7)/8)
		mask[0] = 1
		mask[(arity-1)/8] |= 1 << ((arity - 1) % 8)
		wire := trailer(arity, 0, mask)
		fact, err := readSummary(strings.NewReader(wire), arity)
		if err != nil || fact == nil {
			t.Fatalf("missing summary for arity %d: %v", arity, err)
		}
		bits := fact.ReadOnly
		if err != nil || !bytes.Equal(bits, mask) || !readsParam(bits, 0) || !readsParam(bits, arity-1) || readsParam(bits, arity) {
			t.Errorf("arity %d: got %x, %v", arity, bits, err)
		}
		for i := range len(wire) {
			got, err := readSummary(strings.NewReader(wire[:i]), arity)
			if got != nil || i >= len(summaryMagic) && err == nil {
				t.Errorf("arity %d truncated to %d: got %v, %v", arity, i, got, err)
			}
		}
	}
	for _, tc := range []struct {
		arity int
		tag   uint64
		mask  []byte
	}{
		{0, 0, nil}, {0, freshResult, nil}, {1, 0, []byte{0}}, {2, firstParamResult + 1, []byte{0}},
	} {
		fact, err := readSummary(strings.NewReader(trailer(tc.arity, tc.tag, tc.mask)), tc.arity)
		if err != nil || fact == nil || fact.Result != tc.tag || !bytes.Equal(fact.ReadOnly, tc.mask) {
			t.Errorf("arity %d tag %d: %v, %v", tc.arity, tc.tag, fact, err)
		}
	}
	for _, wire := range []string{
		trailer(0, 0, nil), trailer(1, 0, nil), trailer(2, 0, []byte{1}), trailer(1, 0, []byte{2}), trailer(1, 0, []byte{1, 0}),
		trailer(1, firstParamResult+1, []byte{0}), prefix + "\x81\x00\x00\x01", prefix + "\x01\x80\x00\x01",
		prefix + strings.Repeat("\xff", 10),
	} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err == nil {
			t.Errorf("invalid %x: got %v, %v", wire, got, err)
		}
	}
	for _, wire := range []string{"", "other", summaryMagic + "\x03\x01\xff"} {
		if got, err := readSummary(strings.NewReader(wire), 1); got != nil || err != nil {
			t.Errorf("unknown %x: got %v, %v", wire, got, err)
		}
	}
}

// A scalar/void tag cannot certify an owning slice or one part of a tuple.
func TestUnsupportedSummaryResults(t *testing.T) {
	pos := src.NoXPos
	plain := types.NewStruct(nil)
	field := func(typ *types.Type) *types.Field { return types.NewField(pos, nil, typ) }
	for _, results := range [][]*types.Field{
		{field(types.NewSlice(plain))},
		{field(types.NewPtr(plain)), field(plain)},
	} {
		fn := ir.NewFunc(pos, pos, &types.Sym{Name: "F", Pkg: types.LocalPkg}, types.NewSignature(nil, nil, results))
		wire := strings.NewReader(trailer(0, 0, nil))
		if err := ReadSummary(wire, fn); err == nil || err.Error() != "result kind does not match signature" {
			t.Fatalf("unexpected summary validation: %v", err)
		}
	}
}

func TestElementSummary(t *testing.T) {
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	rows := types.NewSlice(word)
	result := types.NewPtr(word)
	for _, tc := range []struct {
		name   string
		args   []*types.Type
		result *types.Type
		mask   byte
		valid  bool
	}{
		{"single", []*types.Type{rows}, result, 0, true},
		{"after scalar", []*types.Type{word, rows}, result, 0, true},
		{"no source", []*types.Type{word}, result, 0, false},
		{"ambiguous", []*types.Type{rows, rows}, result, 0, false},
		{"other input", []*types.Type{rows, result}, result, 0, false},
		{"not a borrow", []*types.Type{rows}, word, 0, false},
		{"wrong type", []*types.Type{rows}, types.NewPtr(types.Types[types.TINT64]), 0, false},
		{"nonretaining", []*types.Type{rows}, result, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []*types.Field
			for _, typ := range tc.args {
				args = append(args, types.NewField(pos, nil, typ))
			}
			sig := types.NewSignature(nil, args, []*types.Field{types.NewField(pos, nil, tc.result)})
			fn := ir.NewFunc(pos, pos, &types.Sym{Name: "Find", Pkg: types.LocalPkg}, sig)
			wire := strings.NewReader(trailer(len(args), elementResult, []byte{tc.mask}))
			if err := ReadSummary(wire, fn); (err == nil) != tc.valid {
				t.Fatalf("valid = %t, error = %v", tc.valid, err)
			}
		})
	}
}

func TestFixedSliceSummarySize(t *testing.T) {
	initReleaseTestTypes()
	for width := uint64(1); width <= 129; width++ {
		const maxBytes = 1 << 48
		limit := maxBytes / width
		for _, capacity := range []uint64{0, 1, limit, limit + 1, ^uint64(0)} {
			payload := binary.AppendUvarint(nil, capacity)
			payload = binary.AppendUvarint(payload, width)
			payload = binary.AppendUvarint(payload, capacity)
			wire := trailer(0, fixedSliceResult, payload)
			fact, err := readSummary(strings.NewReader(wire), 0)
			if width > 128 || capacity == 0 || capacity > limit {
				if err == nil || fact != nil {
					t.Errorf("accepted %d elements of width %d", capacity, width)
				}
				continue
			}
			if err != nil || fact == nil || fact.SliceCap != capacity || fact.SliceLen != capacity || fact.ElemBytes != width {
				t.Errorf("capacity %d, width %d: got %v, %v", capacity, width, fact, err)
			}
		}
	}
}

func TestFixedSliceSummaryResultType(t *testing.T) {
	initReleaseTestTypes()
	word := types.Types[types.TINT64]
	for _, typ := range []*types.Type{word, types.NewPtr(word)} {
		result := types.NewField(src.NoXPos, nil, typ)
		fn := ir.NewFunc(src.NoXPos, src.NoXPos, &types.Sym{Name: "F", Pkg: types.LocalPkg}, types.NewSignature(nil, nil, []*types.Field{result}))
		if err := ReadSummary(strings.NewReader(trailer(0, fixedSliceResult, []byte{1, 8, 0})), fn); err == nil || err.Error() != "result kind does not match signature" {
			t.Errorf("fixed slice record with result %v: %v", typ, err)
		}
	}
}

func TestErrorEffectsSummary(t *testing.T) {
	for i := range 256 {
		flags := byte(i)
		data := []byte{flags, 0}
		param := 0
		if flags&errorCount != 0 {
			data = []byte{flags, 1, 0}
			param = 1
		}
		wire := trailer(1, staticErrorResult, data)
		fact, err := readSummary(strings.NewReader(wire), 1)
		badSignal := flags&errorUnwinds != 0 && flags&^(errorSchedules|errorOwnedSlice) != errorUnwinds
		if badSignal || flags&(errorView|errorViewWrite) != 0 || flags&errorOwnedSlice != 0 && param != 0 || flags&errorNonnegative != 0 && param == 0 {
			if err == nil || fact != nil {
				t.Fatalf("accepted unknown effects %#x", flags)
			}
			continue
		}
		if err != nil || fact == nil || !fact.ErrorResult || fact.Unwinds != (flags&errorUnwinds != 0) || (fact.Result == ownedSliceResult) != (flags&errorOwnedSlice != 0) || fact.ElementsOnly != (flags&1 != 0) ||
			fact.Schedules != (flags&2 != 0) || fact.CountParam != param || fact.CountAllLengths != (flags&errorNonnegative != 0) || readsParam(fact.ReadOnly, 0) {
			t.Fatalf("effects %#x: got %+v, %v", flags, fact, err)
		}
	}
	for _, tc := range []struct {
		arity int
		data  []byte
	}{
		{1, nil},
		{1, []byte{errorSchedules}},
		{0, []byte{errorElements}},
		{0, []byte{errorCount, 1}},
		{1, []byte{errorCount, 0, 0}},
		{1, []byte{errorCount, 2, 0}},
		{1, []byte{errorCount, 1}},
		{1, []byte{errorCount, 0x81, 0, 0}},
	} {
		wire := trailer(tc.arity, staticErrorResult, tc.data)
		if fact, err := readSummary(strings.NewReader(wire), tc.arity); err == nil || fact != nil {
			t.Fatalf("accepted invalid effects %x", wire)
		}
	}
}

func TestSummaryRuntimeFault(t *testing.T) {
	valid := trailer(0, fallibleValuesResult, nil)
	prefix := faultMagic + string([]byte{faultDivide})
	for k := faultRuntime; int(k) < len(faultMessages); k++ {
		data := faultMagic + string([]byte{k}) + valid
		got, err := readSummary(strings.NewReader(data), 0)
		if err != nil || got == nil || !got.Unwinds || got.RuntimeFault != k {
			t.Errorf("fault %d: got %+v, %v", k, got, err)
		}
	}
	for _, data := range []string{
		faultMagic, prefix, prefix + summaryMagic, prefix + prefix + valid,
		prefix + trailer(0, 0, nil), faultMagic + "\x00" + valid,
		faultMagic + string([]byte{byte(len(faultMessages))}) + valid,
	} {
		if got, err := readSummary(strings.NewReader(data), 0); got != nil || err == nil {
			t.Errorf("accepted invalid fault %x: %+v, %v", data, got, err)
		}
	}
}

func FuzzReadSummary(f *testing.F) {
	initReleaseTestTypes()
	f.Add(uint16(1), trailer(1, 0, []byte{1}))
	f.Add(uint16(1), trailer(1, fieldResult, []byte{8, 0}))
	f.Add(uint16(1), trailer(1, ownedSliceResult, []byte{1}))
	f.Add(uint16(1), trailer(1, elementsSliceResult, []byte{1}))
	f.Add(uint16(1), trailer(1, fallibleSliceResult, []byte{1}))
	f.Add(uint16(1), trailer(1, staticErrorResult, []byte{errorOwnedSlice | errorUnwinds, 1}))
	f.Add(uint16(1), trailer(1, rowResult, []byte{1}))
	f.Add(uint16(8), trailer(8, 1, []byte{0xff}))
	f.Add(uint16(9), trailer(9, firstParamResult, []byte{0, 1}))
	f.Add(uint16(0), trailer(0, fixedRecordResult, []byte{1, 4, 8, 2}))
	f.Add(uint16(0), trailer(0, fixedSliceResult, []byte{4, 8, 2}))
	f.Add(uint16(9), trailer(9, fixedSliceResult, []byte{4, 8, 0, 0, 0}))
	f.Add(uint16(1), trailer(1, lengthViewResult, []byte{0, 0, 0}))
	f.Add(uint16(1), trailer(1, writeLengthViewResult, []byte{0, 2, 0}))
	f.Add(uint16(0), causeMagic+trailer(0, staticErrorResult, []byte{0}))
	f.Add(uint16(0), presenceMagic+trailer(0, staticErrorResult, []byte{0}))
	f.Add(uint16(3), intervalMagic+"\x02\x03"+trailer(3, writeViewResult, []byte{0, 0}))
	f.Add(uint16(2), trailer(2, writeViewResult, []byte{0, 2}))
	f.Add(uint16(2), trailer(2, dynamicViewResult, []byte{0, 2}))
	f.Add(uint16(2), trailer(2, staticErrorResult, []byte{errorView | errorViewWrite | errorSchedules, 3, 0}))
	f.Add(uint16(1), trailer(1, staticErrorResult, []byte{errorView, 0, 0}))
	f.Add(uint16(1), trailer(1, viewResult, []byte{0, 1, 0, 0}))
	f.Add(uint16(2), trailer(2, stringViewResult, []byte{0, 2}))
	f.Add(uint16(1), trailer(1, messageResult, []byte{0}))
	f.Add(uint16(2), trailer(2, comparisonResult, []byte{0}))
	f.Add(uint16(0), summaryMagic)
	f.Add(uint16(2), sliceResultsMagic+"\x02\x02\x01"+trailer(2, ownedSliceResult, []byte{1}))
	f.Add(uint16(1), lengthMagic+"\x01\x00"+trailer(1, 0, []byte{1}))
	f.Add(uint16(2), matchMagic+"\x02\x01\x02"+trailer(2, 0, []byte{0}))
	f.Add(uint16(2), lengthMagic+"\x02\x03"+workMagic+"\x40\x00"+trailer(2, elementsResult, []byte{3}))
	f.Add(uint16(1), workMagic+"\x40\x00"+trailer(1, 0, []byte{1}))
	for flags := byte(0); flags <= errorElements|errorSchedules; flags++ {
		f.Add(uint16(1), trailer(1, staticErrorResult, []byte{flags, 0}))
		f.Add(uint16(2), trailer(2, staticErrorResult, []byte{flags | errorCount, 2, 0}))
		f.Add(uint16(2), trailer(2, staticErrorResult, []byte{flags | errorCount | errorNonnegative, 2, 0}))
	}
	f.Add(uint16(1), trailer(1, textErrorResult, []byte{errorView, 0, 0}))
	f.Add(uint16(0), trailer(0, textErrorResult, []byte{0}))
	f.Add(uint16(1), trailer(1, textErrorResult, []byte{errorElements | errorSchedules, 1}))
	f.Add(uint16(0), trailer(0, fallibleValuesResult, nil))
	f.Add(uint16(0), faultMagic+string([]byte{faultDivide})+trailer(0, fallibleValuesResult, nil))
	f.Add(uint16(1), trailer(1, fallibleOwnerResult, []byte{0}))
	f.Add(uint16(2), trailer(2, boundedStringResult, []byte{1, 100, 0}))
	f.Add(uint16(2), trailer(2, productStringResult, []byte{1, 0, 0}))
	f.Add(uint16(2), trailer(2, rangeStringResult, []byte{1, 2, 36, 0}))
	f.Add(uint16(2), trailer(2, elementsResult, []byte{3}))
	f.Add(uint16(2), trailer(2, elementsStringResult, []byte{3}))
	f.Add(uint16(2), trailer(2, strideResult, []byte{2, 2}))
	f.Add(uint16(2), trailer(2, appendWriterResult, []byte{4, 0}))
	f.Add(uint16(4), trailer(4, rangeWriterResult, []byte{3, 2, 36, 65, 0}))
	f.Add(uint16(2), trailer(2, rangeWriterResult, []byte{1, 2, 36, 65, 0}))
	f.Add(uint16(1), trailer(1, prefixOwnerResult, []byte{6, 0, 1}))
	f.Add(uint16(1), trailer(1, prefixResult, []byte{4, littleEndian, 1}))
	f.Fuzz(func(t *testing.T, count uint16, data string) {
		fact, err := readSummary(strings.NewReader(data), int(count))
		if fact == nil {
			return
		}
		tail := fact.ReadOnly
		if fact.Result == fieldResult {
			tail = append(binary.AppendUvarint(nil, fact.FieldOffset), tail...)
		}
		if fact.Result == viewResult && !fact.View.Dynamic {
			tail = append(appendView(nil, fact.View), tail...)
		}
		if fact.Result == fixedSliceResult {
			tail = binary.AppendUvarint(nil, fact.SliceCap)
			tail = binary.AppendUvarint(tail, fact.ElemBytes)
			tail = binary.AppendUvarint(tail, fact.SliceLen)
			tail = append(tail, fact.ReadOnly...)
		}
		tag := fact.Result
		if fact.WritesView {
			tag = writeViewResult
			if fact.View.BoundedTrim {
				tag = writeLengthViewResult
			}
		} else if fact.View.BoundedTrim {
			tag = lengthViewResult
		} else if fact.View.Dynamic {
			tag = dynamicViewResult
		}
		if fact.View.BoundedTrim {
			tail = append(binary.AppendUvarint(nil, uint64(fact.View.MaxTrim)), tail...)
		}
		if fact.View.Dynamic || fact.Result == stringViewResult {
			source := uint64(fact.View.Source)
			if fact.View.Dynamic {
				source <<= 1
				if fact.ViewWithinLen {
					source++
				}
			}
			tail = append(binary.AppendUvarint(nil, source), tail...)
		}
		if fact.SliceField != 0 {
			tag = fixedRecordResult
			tail = append(binary.AppendUvarint(nil, fact.SliceField), tail...)
		}
		if fact.ErrorResult {
			tag = staticErrorResult
			if fact.Result == freshResult || fact.Result == stringViewResult {
				tag = textErrorResult
			}
			if fact.CountParam != 0 {
				tail = append(binary.AppendUvarint(nil, uint64(fact.CountParam)), tail...)
			}
			tail = append([]byte{errorEffects(*fact)}, tail...)
		} else if fact.Unwinds && fact.Result == 0 {
			tag = fallibleValuesResult
		} else if fact.Unwinds && fact.Result == ownedSliceResult {
			tag = fallibleSliceResult
		} else if fact.Unwinds {
			tag = fallibleOwnerResult
		}
		if fact.IntRange != nil && !fact.AppendWriter {
			if r := fact.IntRange; r.StringBytes {
				tag = boundedStringResult
				pair := binary.AppendUvarint(nil, uint64(r.Param))
				pair = binary.AppendUvarint(pair, uint64(r.High))
				tail = append(pair, tail...)
			} else if r.Length != 0 {
				tag = productStringResult
				pair := binary.AppendUvarint(nil, uint64(r.Param))
				pair = binary.AppendUvarint(pair, uint64(r.Length-1))
				tail = append(pair, tail...)
			} else {
				tag = rangeStringResult
				tail = append(appendRange(nil, fact.IntRange), tail...)
			}
		}
		if fact.ElementsOnly && !fact.ErrorResult {
			switch fact.Result {
			case 0:
				tag = elementsResult
			case freshResult:
				tag = elementsStringResult
			case ownedSliceResult:
				tag = elementsSliceResult
			default:
				t.Fatalf("unexpected result %d with element-only reads", fact.Result)
			}
		} else if fact.Stride != 0 {
			tag = strideResult
			tail = append(binary.AppendUvarint(nil, fact.Stride), tail...)
		} else if fact.AppendWriter {
			tag = appendWriterResult
			tail = append(binary.AppendUvarint(nil, fact.MinLength), tail...)
			if fact.IntRange != nil {
				tag = rangeWriterResult
				tail = append(appendRange(nil, fact.IntRange), tail...)
			}
		} else if fact.MinLength != 0 {
			tag = prefixResult
			if fact.Result == freshResult {
				tag = prefixOwnerResult
			}
			tail = append(binary.AppendUvarint(nil, fact.MinLength), append([]byte{fact.WordOrder}, tail...)...)
		}
		tail = appendKeySummary(tail, fact.RetainedKeys)
		want := trailer(int(count), tag, tail)
		if fact.RuntimeFault != 0 {
			want = faultMagic + string([]byte{fact.RuntimeFault}) + want
		}
		if fact.Work != 0 || fact.WorkParam != 0 {
			n := binary.AppendUvarint(nil, uint64(fact.Work))
			n = binary.AppendUvarint(n, uint64(fact.WorkParam))
			if fact.WorkParam != 0 {
				n = binary.AppendUvarint(n, uint64(fact.WorkScale))
			}
			want = workMagic + string(n) + want
		}
		if b := fact.Length; b != nil {
			flags := uint64(b.Result) * 16
			if b.Strict {
				flags += 2
			}
			if b.Nonnegative {
				flags++
			}
			if b.Progress {
				flags += 4
			}
			if b.OnePast {
				flags += 8
			}
			n := binary.AppendUvarint(nil, uint64(b.Param+1))
			want = string(binary.AppendUvarint(n, flags)) + want
			if b.MatchByte == 0 {
				want = lengthMagic + want
			} else {
				want = matchMagic + string(binary.AppendUvarint(nil, uint64(b.MatchByte))) + want
			}
		}
		if len(fact.SliceResults) != 0 {
			data := binary.AppendUvarint(nil, uint64(len(fact.SliceResults)))
			for _, result := range fact.SliceResults {
				bits := uint64(result.LengthParam) * 2
				if result.ExplicitCap {
					bits++
				}
				data = binary.AppendUvarint(data, bits)
			}
			want = sliceResultsMagic + string(data) + want
		}
		if w := fact.View.Window; w != [2]int{} {
			data := binary.AppendUvarint(nil, uint64(w[0]))
			want = intervalMagic + string(binary.AppendUvarint(data, uint64(w[1]))) + want
		}
		if fact.ErrorMode == ir.ErrorMatch {
			want = causeMagic + want
		} else if fact.ErrorMode == ir.ErrorPresence {
			want = presenceMagic + want
		}
		if err != nil || len(fact.ReadOnly) != (int(count)+7)/8 || want != data {
			t.Fatalf("noncanonical result for %d formals: %v, %v", count, fact, err)
		}
	})
}

func TestFreshPointerSummarySize(t *testing.T) {
	initReleaseTestTypes()
	byteType := types.Types[types.TUINT8]
	for _, size := range []int64{0, 1, maxOwnedBytes, maxOwnedBytes + 1} {
		ptr := types.NewPtr(types.NewArray(byteType, size))
		result := types.NewField(src.NoXPos, nil, ptr)
		fn := ir.NewFunc(src.NoXPos, src.NoXPos, &types.Sym{Name: "F", Pkg: types.LocalPkg}, types.NewSignature(nil, nil, []*types.Field{result}))
		if valid := freshPointerType(fn.Type()); valid != (size > 0 && size <= maxOwnedBytes) {
			t.Fatalf("fresh pointer to %d bytes: valid=%t", size, valid)
		}
		if !validOwnedBytes(size) {
			err := ReadSummary(strings.NewReader(trailer(0, freshResult, nil)), fn)
			if err == nil || err.Error() != "result kind does not match signature" {
				t.Errorf("fresh pointer to %d bytes: %v", size, err)
			}
		}
	}
}

func TestViewSummary(t *testing.T) {
	for _, tc := range []struct {
		v  ir.OwnershipView
		ok bool
	}{
		{ir.OwnershipView{Low: 0, High: -1, Max: -1}, true},
		{ir.OwnershipView{Low: 7, High: 7, Max: 8}, true},
		{ir.OwnershipView{Low: 7, High: 8, Max: -1}, true},
		{ir.OwnershipView{Low: 1, High: 0, Max: 1}, false},
		{ir.OwnershipView{Low: 0, High: 1, Max: 0}, false},
		{ir.OwnershipView{Low: 0, High: -1, Max: 0}, false},
		{ir.OwnershipView{Low: 0, High: 1, Max: maxOwnedBytes + 1}, false},
		{ir.OwnershipView{Low: -1, High: 0, Max: 0}, false},
		{ir.OwnershipView{Low: 0, High: -2, Max: 0}, false},
	} {
		body := append(appendView(nil, tc.v), 0)
		for _, arity := range []int{0, 1, 2} {
			wire := trailer(arity, viewResult, body)
			fact, err := readSummary(strings.NewReader(wire), arity)
			if tc.ok && arity == 1 {
				if err != nil || fact == nil || fact.View != tc.v {
					t.Fatalf("view %v: got %v, %v", tc.v, fact, err)
				}
			} else if err == nil || fact != nil {
				t.Fatalf("accepted view %v with %d parameters", tc.v, arity)
			}
		}
	}
}

func TestStringResultSummaryReject(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	sym := func(name string) *types.Sym { return &types.Sym{Name: name, Pkg: types.LocalPkg} }
	f := func(name string, t *types.Type) *types.Field { return types.NewField(pos, sym(name), t) }
	x, y, out := f("x", str), f("y", str), types.NewField(pos, nil, str)
	for _, tc := range []struct {
		name   string
		params []*types.Field
		result *types.Field
		tag    uint64
		mask   byte
	}{
		{"message read only", []*types.Field{x}, f("r", types.ErrorType), messageResult, 1},
		{"message wrong output", []*types.Field{x}, out, messageResult, 0},
		{"message extra parameter", []*types.Field{x, y}, f("r", types.ErrorType), messageResult, 0},
		{"message wrong storage", []*types.Field{f("x", types.Types[types.TINT])}, f("r", types.ErrorType), messageResult, 0},
		{"message blank", []*types.Field{f("_", str)}, f("r", types.ErrorType), messageResult, 0},
		{"view returns read only parameter", []*types.Field{x, y}, out, stringViewResult, 1},
		{"view missing source", []*types.Field{f("_", str)}, out, stringViewResult, 0},
		{"view wrong source", []*types.Field{f("i", types.Types[types.TINT])}, out, stringViewResult, 0},
		{"view named result", []*types.Field{x}, f("r", str), stringViewResult, 0},
		{"list retained input marked read only", []*types.Field{x}, types.NewField(pos, nil, types.NewSlice(str)), freshResult, 1},
		{"list missing source", []*types.Field{f("x", types.Types[types.TINT])}, types.NewField(pos, nil, types.NewSlice(str)), freshResult, 0},
		{"list named result", []*types.Field{x}, f("a", types.NewSlice(str)), freshResult, 0},
		{"list no slice", []*types.Field{x}, out, elementsStringResult, 1},
		{"list writes", []*types.Field{f("a", types.NewSlice(str))}, out, elementsStringResult, 0},
		{"list wrong result", []*types.Field{f("a", types.NewSlice(str))}, types.NewField(pos, nil, types.Types[types.TINT]), elementsStringResult, 1},
		{"named fresh", []*types.Field{x}, f("r", str), freshResult, 0},
		{"named relay", []*types.Field{x}, f("r", str), firstParamResult, 0},
		{"ambiguous relay", []*types.Field{x, y}, out, firstParamResult, 0},
		{"read only relay", []*types.Field{x}, out, firstParamResult, 1},
		{"different types", []*types.Field{f("x", types.Types[types.TINT])}, out, firstParamResult, 0},
		{"blank", []*types.Field{f("_", str)}, out, firstParamResult, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, sym("F"), types.NewSignature(nil, tc.params, []*types.Field{tc.result}))
			payload := []byte{tc.mask}
			if tc.tag == stringViewResult {
				payload = append([]byte{0}, payload...)
			}
			wire := trailer(len(tc.params), tc.tag, payload)
			if err := ReadSummary(strings.NewReader(wire), fn); err == nil {
				t.Fatal("accepted inconsistent string result")
			}
		})
	}
}

func TestInvalidCloneSummary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	buf := types.NewSlice(word)
	ptrs := types.NewSlice(types.NewPtr(word))
	for _, tc := range []struct {
		name    string
		in, out *types.Type
		mask    byte
	}{
		{"mutable", buf, buf, 0},
		{"different elements", buf, types.NewSlice(types.Types[types.TUINT8]), 1},
		{"pointers", ptrs, ptrs, 1},
		{"not a slice", word, buf, 1},
	} {
		in := types.NewField(pos, types.LocalPkg.Lookup("source"), tc.in)
		out := types.NewField(pos, nil, tc.out)
		sig := types.NewSignature(nil, []*types.Field{in}, []*types.Field{out})
		fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("Clone"), sig)
		wire := trailer(1, freshResult, []byte{tc.mask})
		if err := ReadSummary(strings.NewReader(wire), fn); err == nil || err.Error() != "result kind does not match signature" {
			t.Errorf("%s: unexpected summary validation: %v", tc.name, err)
		}
	}
}

func TestRejectFallibleSummary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	ptr := types.NewPtr(word)
	for _, tc := range []struct {
		name     string
		arg, out *types.Type
		named    bool
	}{
		{"unexported", word, ptr, false},
		{"NamedResult", word, ptr, true},
		{"Scalar", word, word, false},
		{"FreshString", word, types.Types[types.TSTRING], false},
		{"Alias", ptr, ptr, false},
		{"ZeroSized", word, types.NewPtr(types.NewArray(word, 0)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := types.NewPkg("test/factory", "factory")
			arg := types.NewField(pos, pkg.Lookup("arg"), tc.arg)
			var result *types.Sym
			if tc.named {
				result = pkg.Lookup("result")
			}
			out := types.NewField(pos, result, tc.out)
			fn := ir.NewFunc(pos, pos, pkg.Lookup(tc.name), types.NewSignature(nil, []*types.Field{arg}, []*types.Field{out}))
			wire := trailer(1, fallibleOwnerResult, []byte{0})
			if err := ReadSummary(strings.NewReader(wire), fn); err == nil {
				t.Fatal("accepted incompatible failure effect")
			}
		})
	}
}

func TestRejectFailureValuesSummary(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	for _, tc := range []struct {
		name string
		out  *types.Type
		mask byte
	}{
		{"private", word, 0},
		{"Pointer", types.NewPtr(word), 0},
		{"String", types.Types[types.TSTRING], 0},
		{"Array", types.NewArray(word, 17), 0},
		{"ScalarMask", word, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := types.NewPkg("test/values", "values")
			arg := types.NewField(pos, pkg.Lookup("n"), word)
			out := types.NewField(pos, nil, tc.out)
			fn := ir.NewFunc(pos, pos, pkg.Lookup(tc.name), types.NewSignature(nil, []*types.Field{arg}, []*types.Field{out}))
			wire := trailer(1, fallibleValuesResult, []byte{tc.mask})
			if err := ReadSummary(strings.NewReader(wire), fn); err == nil {
				t.Fatal("accepted incompatible result or loan")
			}
		})
	}
}

func TestSplitSummary(t *testing.T) {
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	initReleaseTestTypes()
	pos := src.NoXPos
	sym := func(name string) *types.Sym { return &types.Sym{Name: name, Pkg: types.LocalPkg} }
	text := types.NewField(pos, nil, types.Types[types.TSTRING])
	status := types.NewField(pos, nil, types.Types[types.TBOOL])
	named := types.NewField(pos, sym("part"), text.Type)
	params := []*types.Field{types.NewField(pos, sym("s"), text.Type), types.NewField(pos, sym("sep"), text.Type)}
	for _, tc := range []struct {
		name    string
		results []*types.Field
		mask    byte
		valid   bool
	}{
		{"prefix", []*types.Field{text, status}, 2, true},
		{"split", []*types.Field{text, text, status}, 2, true},
		{"claimed independent", []*types.Field{text, text, status}, 3, false},
		{"wrong source", []*types.Field{status, text, status}, 2, false},
		{"without status", []*types.Field{text, text}, 2, true},
		{"extra status", []*types.Field{text, status, status}, 2, false},
		{"three views", []*types.Field{text, text, text, status}, 2, true},
		{"mixed names", []*types.Field{text, named, status}, 2, false},
		{"unnamed status", []*types.Field{named, status}, 2, false},
		{"named", []*types.Field{named, types.NewField(pos, sym("ok"), status.Type)}, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, sym("Split"), types.NewSignature(nil, params, tc.results))
			wire := trailer(len(params), stringViewResult, []byte{0, tc.mask})
			if err := ReadSummary(strings.NewReader(wire), fn); (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
		})
	}
}

// Specializing a callback can introduce extra borrowed parameters. A
// returned substring still borrows exactly the first string, and no
// capture may change the archive's retention mask for that source.
func FuzzStringViewSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("stringview.summary", "summary")
	str, integer := types.Types[types.TSTRING], types.Types[types.TINT]
	ptr := types.NewPtr(integer)
	kinds := []*types.Type{str, ptr, types.NewSlice(integer), integer, types.NewSlice(str), types.NewPtr(ptr), types.NewMap(integer, integer), types.NewSlice(ptr)}
	for i := range kinds {
		for mask := range 4 {
			f.Add(byte(i), byte(mask), byte(0))
		}
	}
	f.Fuzz(func(t *testing.T, kind, mask, flags byte) {
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		first := types.NewField(pos, pkg.Lookup("s"), str)
		second := types.NewField(pos, pkg.Lookup("capture"), kinds[kind&7])
		result := types.NewField(pos, nil, str)
		if flags&1 != 0 {
			first.Sym = pkg.Lookup("_")
		}
		if flags&2 != 0 {
			second.Sym = nil
		}
		if flags&4 != 0 {
			result.Sym = pkg.Lookup("out")
		}
		if flags&8 != 0 {
			first.Type = integer
		}
		if flags&16 != 0 {
			result.Type = integer
		}
		sig := types.NewSignature(nil, []*types.Field{first, second}, []*types.Field{result})
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Trim"), sig)
		wire := trailer(2, stringViewResult, []byte{0, mask})
		err := ReadSummary(strings.NewReader(wire), fn)
		fact, saved := typecheck.Target.OwnershipSummaries[fn]
		want := flags&29 == 0 && kind&7 <= 3 && (mask == 0 || mask == 2 && flags&2 == 0 && kind&7 < 3)
		if saved != want || (err == nil) != want || saved && (fact.Result != stringViewResult || !bytes.Equal(fact.ReadOnly, []byte{mask})) {
			t.Fatalf("kind %d mask %d flags %d: saved=%v, want %v: %v", kind, mask, flags, saved, want, err)
		}
	})
}

func TestWorkEstimate(t *testing.T) {
	const huge = 1<<63 - 1
	for _, tc := range []struct{ trips, work, want int64 }{
		{huge, huge, parallelWork},
		{0, parallelWork, 0},
		{1, 0, 1},
		{1023, 1024, 1023 * 1024},
		{1024, 1024, parallelWork},
	} {
		if got := repeatedWork(tc.trips, tc.work); got != tc.want {
			t.Errorf("%d trips of %d: got %d want %d", tc.trips, tc.work, got, tc.want)
		}
	}
	// A cost on its own cannot certify a function. A prefix with a
	// corrupt mask must fail the ordinary validation too.
	wire := trailer(1, 0, []byte{1})
	for _, input := range []string{
		workMagic + "\x00" + wire, workMagic + string(binary.AppendUvarint(nil, parallelWork+1)) + wire,
		workMagic + "\x80\x00" + wire, workMagic + "\x01", workMagic + "\x01" + trailer(1, 0, []byte{2}),
	} {
		if fact, err := readSummary(strings.NewReader(input), 1); fact != nil || err == nil {
			t.Errorf("accepted invalid work summary %x: %v, %v", input, fact, err)
		}
	}
	pkg := ir.NewPackage(true)
	fn := new(ir.Func)
	workEstimates{fn: {Work: parallelWork}}.publish(pkg)
	if _, ok := pkg.OwnershipSummaries[fn]; ok {
		t.Fatal("work estimate created a borrow summary")
	}
}

func TestErrorViewSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("view.error", "leaf")
	buf := types.NewSlice(types.Types[types.TUINT8])
	params := []*types.Field{types.NewField(pos, pkg.Lookup("n"), types.Types[types.TINT]), types.NewField(pos, pkg.Lookup("s"), buf)}
	for i := range 256 {
		flags := byte(i)
		for _, source := range []byte{0, 1, 2, 3, 4, 5} {
			sig := types.NewSignature(nil, params, []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, types.ErrorType)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Prefix"), sig)
			wire := trailer(2, staticErrorResult, []byte{flags, source, 0})
			err := ReadSummary(strings.NewReader(wire), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			want := flags&errorView != 0 && flags & ^(errorView|errorViewWrite|errorSchedules) == 0 && source>>1 == 1
			if (err == nil) != want || ok != want || ok && (!fact.ErrorResult || fact.Result != viewResult || fact.View.Source != 1 || !fact.View.Dynamic || fact.ViewWithinLen != (source == 3) || fact.WritesView != (flags&errorViewWrite != 0) || fact.Schedules != (flags&errorSchedules != 0)) {
				t.Fatalf("flags=%x source=%d: got %+v, %v", flags, source, fact, err)
			}
		}
	}
}

func TestLengthResultSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("length.summary", "length")
	word := types.Types[types.TINT]
	buf := types.NewSlice(types.Types[types.TUINT8])
	wire := trailer(1, 0, []byte{1})
	for _, tc := range []struct {
		name     string
		arg, out *types.Type
		data     string
		want     bool
	}{
		{"bytes", buf, word, "\x01\x00" + wire, true},
		{"string", types.Types[types.TSTRING], word, "\x01\x00" + trailer(1, 0, []byte{0}), true},
		{"scalar", word, word, "\x01\x00" + trailer(1, 0, []byte{0}), false},
		{"noninteger", buf, types.Types[types.TBOOL], "\x01\x00" + wire, false},
		{"missing", buf, word, "", false},
		{"wrong component", buf, word, "\x01\x10" + wire, false},
		{"one past without strict bound", buf, word, "\x01\x08" + wire, false},
		{"redundant one past", buf, word, "\x01\x0b" + wire, false},
		{"progress without lower bound", buf, word, "\x01\x04" + wire, false},
		{"truncated", buf, word, "\x01", false},
		{"overlong component", buf, word, "\x01\x80\x00" + wire, false},
		{"zero", buf, word, "\x00" + wire, false},
		{"out of range", buf, word, "\x02" + wire, false},
		{"noncanonical", buf, word, "\x81\x00" + wire, false},
		{"extra", buf, word, "\x01\x00" + wire + "\x00", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			param := types.NewField(pos, pkg.Lookup("p"), tc.arg)
			sig := types.NewSignature(nil, []*types.Field{param}, []*types.Field{types.NewField(pos, nil, tc.out)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Find"), sig)
			err := ReadSummary(strings.NewReader(lengthMagic+tc.data), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.want || ok != tc.want || ok && (fact.Length == nil || *fact.Length != (ir.OwnershipLength{})) {
				t.Fatalf("want accepted=%t, got %+v, %v", tc.want, fact, err)
			}
		})
	}
}

func TestOwnedSliceSummary(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	buf := types.NewSlice(word)
	ptrs := types.NewSlice(types.NewPtr(word))
	for _, tc := range []struct {
		name    string
		in, out *types.Type
		tag     uint64
		mask    byte
		valid   bool
	}{
		{"scalar input", word, buf, ownedSliceResult, 0, true},
		{"fallible", word, buf, fallibleSliceResult, 0, true},
		{"fallible scalar", word, word, fallibleSliceResult, 0, false},
		{"fallible pointers", word, ptrs, fallibleSliceResult, 0, false},
		{"wrong signal", word, buf, fallibleValuesResult, 0, false},
		{"read only", buf, buf, elementsSliceResult, 1, true},
		{"capacity dependent", buf, buf, ownedSliceResult, 1, true},
		{"mutable elements proof", buf, buf, elementsSliceResult, 0, false},
		{"missing slice argument", word, buf, elementsSliceResult, 0, false},
		{"scalar output", word, word, ownedSliceResult, 0, false},
		{"pointer output", word, ptrs, ownedSliceResult, 0, false},
		{"pointer input", ptrs, buf, ownedSliceResult, 0, false},
		{"oversized element", word, types.NewSlice(types.NewArray(word, 17)), ownedSliceResult, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := types.NewField(pos, types.LocalPkg.Lookup("src"), tc.in)
			out := types.NewField(pos, nil, tc.out)
			sig := types.NewSignature(nil, []*types.Field{in}, []*types.Field{out})
			fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("Build"), sig)
			wire := trailer(1, tc.tag, []byte{tc.mask})
			err := ReadSummary(strings.NewReader(wire), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.valid || ok != tc.valid || ok && (fact.Result != ownedSliceResult || fact.ElementsOnly != (tc.tag == elementsSliceResult) || fact.Unwinds != (tc.tag == fallibleSliceResult)) {
				t.Fatalf("got %+v, %v, want valid=%v", fact, err, tc.valid)
			}
			if !tc.valid {
				return
			}
			// The reader sees the source signature. The writer sees
			// the checked ABI, including any extra failure result.
			if fact.Unwinds {
				failure := types.NewField(pos, nil, types.Types[types.TBOOL])
				fn.Nname.SetType(types.NewSignature(nil, sig.Params(), []*types.Field{out, failure}))
			}
			var encoded bytes.Buffer
			WriteSummary(&encoded, fn)
			if encoded.String() != wire {
				t.Fatalf("re-encoded summary %x, want %x", encoded.Bytes(), wire)
			}
		})
	}
}

// A dictionary and a matching signature cannot stand in for the
// per-instantiation body proof. Even when this package has materialized
// the body, its transfer facts must come from checking that copy.
func TestOwnedSliceShapeArchive(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	dict := types.NewField(pos, types.LocalPkg.Lookup(typecheck.LocalDictName), types.NewPtr(types.NewArray(types.Types[types.TUINTPTR], 1)))
	buf := types.NewSlice(types.Types[types.TUINT8])
	out := []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, buf)}
	sig := types.NewSignature(nil, []*types.Field{dict}, out)
	sig.SetHasShape(true)
	fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("Produce"), sig)
	fn.SetDupok(true)
	if ownedSliceSignature(fn) {
		t.Fatal("shape without a body")
	}
	fn.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{ir.NewNilExpr(pos, buf), ir.NewNilExpr(pos, buf)})}
	if !ownedSliceSignature(fn) {
		t.Fatal("expected eligible instantiated signature")
	}
	if err := ReadSummary(strings.NewReader(trailer(1, ownedSliceResult, []byte{0})), fn); err == nil || err.Error() != "result kind does not match signature" || returnsOwnedSlice(fn) {
		t.Fatalf("imported transfer for instantiated body: %v", err)
	}
}

// The same slice-and-error signature can describe an owner or a
// view. Neither contract is transferable to a generic instantiation,
// even if its hidden dictionary and source parameter both match.
func TestErrorSliceShapeArchive(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	dict := types.NewField(pos, types.LocalPkg.Lookup(typecheck.LocalDictName), types.NewPtr(types.NewArray(types.Types[types.TUINTPTR], 1)))
	buf := types.NewSlice(types.Types[types.TUINT8])
	src := types.NewField(pos, types.LocalPkg.Lookup("src"), buf)
	results := []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, types.ErrorType)}
	sig := types.NewSignature(nil, []*types.Field{dict, src}, results)
	sig.SetHasShape(true)
	fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("Decode"), sig)
	fn.SetDupok(true)
	fn.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{ir.NewNilExpr(pos, buf), ir.NewNilExpr(pos, types.ErrorType)})}
	if !errorShape(fn) {
		t.Fatal("expected eligible instantiated signature")
	}
	for _, data := range [][]byte{{errorUnwinds, 0}, {errorOwnedSlice, 0}, {errorOwnedSlice | errorUnwinds, 0}, {errorView, 2, 0}, {errorView | errorViewWrite, 2, 0}} {
		wire := trailer(2, staticErrorResult, data)
		if fact, err := readSummary(strings.NewReader(wire), 2); fact == nil || err != nil {
			t.Fatalf("invalid test summary %x: %v", data, err)
		}
		err := ReadSummary(strings.NewReader(wire), fn)
		if _, ok := typecheck.Target.OwnershipSummaries[fn]; ok || err == nil {
			t.Errorf("imported effect %x for a shape body: %v", data, err)
		}
	}
}

func TestSliceResultsSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("length.slices", "length")
	word := types.Types[types.TINT]
	buf := types.NewSlice(types.Types[types.TUINT8])
	wire := trailer(1, ownedSliceResult, []byte{0})
	for _, tc := range []struct {
		name     string
		arg, out *types.Type
		data     string
		want     bool
	}{
		{"capacity", word, buf, "\x01\x01" + wire, true},
		{"both", buf, buf, "\x01\x03" + wire, true},
		{"capacity of scalar", word, word, "\x01\x01" + trailer(1, 0, []byte{0}), false},
		{"bytes", buf, buf, "\x01\x02" + wire, true},
		{"string", types.Types[types.TSTRING], buf, "\x01\x02" + wire, true},
		{"scalar input", word, buf, "\x01\x02" + wire, false},
		{"scalar result", buf, word, "\x01\x02" + trailer(1, 0, []byte{0}), false},
		{"fallible", buf, buf, "\x01\x02" + trailer(1, fallibleSliceResult, []byte{0}), false},
		{"missing", buf, buf, "", false},
		{"no results", buf, buf, "\x00" + wire, false},
		{"no bounds", buf, buf, "\x01\x00" + wire, false},
		{"unknown source", buf, buf, "\x01\x04" + wire, false},
		{"wrong arity", buf, buf, "\x02\x01\x02" + wire, false},
		{"noncanonical", buf, buf, "\x01\x81\x00" + wire, false},
		{"truncated", buf, buf, "\xff\xff\xff\xff\x0f" + wire, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			param := types.NewField(pos, pkg.Lookup("p"), tc.arg)
			sig := types.NewSignature(nil, []*types.Field{param}, []*types.Field{types.NewField(pos, nil, tc.out)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Build"), sig)
			data := sliceResultsMagic + tc.data
			err := ReadSummary(strings.NewReader(data), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.want || ok != tc.want || ok && (len(fact.SliceResults) != 1 || fact.SliceResults[0].LengthParam != int(tc.data[1]>>1) || fact.SliceResults[0].ExplicitCap != (tc.data[1]&1 != 0)) {
				t.Fatalf("want accepted=%t, got %+v, %v", tc.want, fact, err)
			}
			if ok {
				var w bytes.Buffer
				WriteSummary(&w, fn)
				if w.String() != data {
					t.Fatalf("round trip: got %q, want %q", w.String(), data)
				}
			}
		})
	}
}

func TestIntervalSummary(t *testing.T) {
	view := trailer(3, writeViewResult, []byte{0, 0})
	const prefix = intervalMagic + "\x03\x02"
	fact, err := readSummary(strings.NewReader(prefix+view), 3)
	if err != nil || fact == nil || !fact.WritesView || fact.View.Window != [2]int{3, 2} {
		t.Fatalf("interval: %v, %v", fact, err)
	}
	for _, wire := range []string{
		prefix, prefix + prefix + view, prefix + trailer(3, 0, []byte{0}),
		intervalMagic + "\x02", intervalMagic + "\x00\x03" + view,
		intervalMagic + "\x02\x01" + view, intervalMagic + "\x02\x02" + view,
		intervalMagic + "\x04\x02" + view, intervalMagic + "\x82\x00\x03" + view,
		intervalMagic + strings.Repeat("\xff", 11) + view,
	} {
		if got, err := readSummary(strings.NewReader(wire), 3); got != nil || err == nil {
			t.Errorf("malformed %q: got %v, %v", wire, got, err)
		}
	}
}

func TestErrorPresenceSummary(t *testing.T) {
	body := trailer(0, staticErrorResult, []byte{0})
	fact, err := readSummary(strings.NewReader(presenceMagic+body), 0)
	if err != nil || fact == nil || fact.ErrorMode != ir.ErrorPresence || !fact.ErrorResult {
		t.Fatalf("read: %+v, %v", fact, err)
	}
	for _, s := range []string{"", presenceMagic + body, body[:len(body)-1], trailer(0, 0, nil)} {
		if fact, err := readSummary(strings.NewReader(presenceMagic+s), 0); fact != nil || err == nil {
			t.Fatalf("accepted %x", s)
		}
	}
}

// Only the scalar and length-bearing inputs in this signature can
// provide a scheduling hint. Test the full importer, including failures
// after decoding the estimate, against the unencoded parameter numbers.
func FuzzWorkInputs(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("work.test", "work")
	var args []*types.Field
	for i, typ := range []*types.Type{types.Types[types.TINT], types.Types[types.TSTRING], types.NewSlice(types.Types[types.TUINT8]), types.Types[types.TBOOL]} {
		args = append(args, types.NewField(pos, pkg.Lookup(string(rune('a'+i))), typ))
	}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Run"), types.NewSignature(nil, args, nil))
	for _, n := range []uint32{0, 1, parallelWork, parallelWork + 1, ^uint32(0)} {
		f.Add(n, uint8(0), uint32(0), false)
		f.Add(uint32(1), uint8(1), n, false)
		f.Add(uint32(0), uint8(3), n, false)
		f.Add(uint32(1), uint8(4), n, false)
		f.Add(uint32(1), uint8(2), n, true)
	}
	f.Fuzz(func(t *testing.T, fixed uint32, param uint8, scale uint32, corrupt bool) {
		typecheck.Target = ir.NewPackage(true)
		data := binary.AppendUvarint([]byte(workMagic), uint64(fixed))
		data = binary.AppendUvarint(data, uint64(param))
		if param != 0 {
			data = binary.AppendUvarint(data, uint64(scale))
		}
		mask := byte(0)
		if corrupt {
			mask = 1 << 4
		}
		wire := string(data) + trailer(4, 0, []byte{mask})
		err := ReadSummary(strings.NewReader(wire), fn)
		fact, installed := typecheck.Target.OwnershipSummaries[fn]
		want := !corrupt && fixed <= parallelWork && (param == 0 && fixed != 0 || param >= 1 && param <= 3 && scale >= 1 && scale <= parallelWork)
		if (err == nil) != want || installed != want {
			t.Fatalf("work %x: want valid=%t, got installed=%t err=%v", data, want, installed, err)
		}
		if !want {
			return
		}
		if fact.Work != fixed || fact.WorkParam != int(param) || param != 0 && fact.WorkScale != scale {
			t.Fatalf("changed scheduling input %+v", fact)
		}
		var buf bytes.Buffer
		WriteSummary(&buf, fn)
		if buf.String() != wire {
			t.Fatalf("rewrote %x as %x", wire, buf.Bytes())
		}
	})
}

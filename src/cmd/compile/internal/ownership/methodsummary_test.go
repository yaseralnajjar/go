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

// Two same-arity methods have distinct effects, including the receiver.
// A malformed second record must not publish the first method's proof.
func TestMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("method.test", "method")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	method := func(name string) *types.Field {
		recv := types.NewField(pos, pkg.Lookup("self"), ptr)
		x := types.NewField(pos, pkg.Lookup("x"), ptr)
		y := types.NewField(pos, pkg.Lookup("y"), word)
		sig := types.NewSignature(recv, []*types.Field{x, y}, nil)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("T."+name), sig)
		m := types.NewField(pos, pkg.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	a, b := method("A"), method("B")
	methods := []*types.Field{a, b}
	fnA, fnB := a.Nname.(*ir.Name).Func, b.Nname.(*ir.Name).Func
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fnA, ir.OwnershipSummary{ReadOnly: []byte{1}})
	saveSummary(typecheck.Target, fnB, ir.OwnershipSummary{ReadOnly: []byte{2}})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	data := buf.String()
	want := methodMagic + string([]byte{objabi.OwnershipVersion, 1, 'A', 3, 1, 1, 'B', 3, 2})
	if data != want {
		t.Fatalf("got directory %x, want %x", data, want)
	}
	reject := func(data string, methods []*types.Field) {
		t.Helper()
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted or partially published invalid method data %x: %v", data, err)
		}
	}
	for i := range len(data) {
		reject(data[:i], methods)
	}
	reject(data, []*types.Field{b, a})
	reject(data+"\x00", methods)
	for _, c := range []byte{4, 8, 128} {
		reject(data[:len(data)-1]+string([]byte{c}), methods)
	}
	reject(data[:len(data)-2]+"\x04\x02", methods)
	reject(data[:len(data)-2]+"\x83\x00\x02", methods)
	reject(data[:len(data)-2]+"\x80\x00", methods)
	reject(data[:len(data)-2]+"\x00\x00", methods)
	reject(data[:4]+"\x00"+data[5:], methods)
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	got := typecheck.Target.OwnershipSummaries
	if len(got) != 2 || !bytes.Equal(got[fnA].ReadOnly, []byte{1}) || !bytes.Equal(got[fnB].ReadOnly, []byte{2}) {
		t.Fatal("method facts changed on import")
	}

	// An omitted body occupies its ordinal but contributes no facts.
	for _, keepB := range []bool{false, true} {
		typecheck.Target = ir.NewPackage(true)
		if keepB {
			saveSummary(typecheck.Target, fnB, got[fnB])
		}
		buf.Reset()
		WriteMethodSummaries(&buf, methods)
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(buf.String()), methods); err != nil {
			t.Fatal(err)
		}
		got := typecheck.Target.OwnershipSummaries
		if _, ok := got[fnA]; ok {
			t.Fatal("summary for omitted method A")
		}
		if fact, ok := got[fnB]; ok != keepB || ok && !bytes.Equal(fact.ReadOnly, []byte{2}) {
			t.Fatalf("method B after omitted method A: %v, %v", fact, ok)
		}
	}
}

func TestReceiverDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("field.test", "field")
	typ := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("S")))
	var fields []*types.Field
	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I"} {
		fields = append(fields, types.NewField(pos, pkg.Lookup(name), types.Types[types.TINT]))
	}
	typ.SetUnderlying(types.NewStruct(fields))
	recv := types.NewField(pos, pkg.Lookup("s"), types.NewPtr(typ))
	sig := types.NewSignature(recv, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("S.M"), sig)
	method := types.NewField(pos, pkg.Lookup("M"), sig)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{0}, ReceiverFields: []byte{1, 1}})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	data := buf.String()
	if !strings.HasSuffix(data, "\x01M\x01\x00\x01\x01") {
		t.Fatalf("unexpected method record %x", data)
	}
	for _, tail := range []string{"", "\x01", "\x00\x00", "\x00\x02", "\x01\x01\x00"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data[:len(data)-2]+tail), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Errorf("accepted malformed receiver mask %x", tail)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	if got := typecheck.Target.OwnershipSummaries[fn].ReceiverFields; !bytes.Equal(got, []byte{1, 1}) {
		t.Fatalf("field mask changed: %x", got)
	}
}

func TestWordMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("word.test", "word")
	receiver := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Order")))
	receiver.SetUnderlying(types.NewStruct(nil))
	recv := types.NewField(pos, pkg.Lookup("o"), receiver)
	b := types.NewField(pos, pkg.Lookup("b"), types.NewSlice(types.Types[types.TUINT8]))
	result := types.NewField(pos, nil, types.Types[types.TUINT32])
	sig := types.NewSignature(recv, []*types.Field{b}, []*types.Field{result})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Order.Word"), sig)
	method := types.NewField(pos, pkg.Lookup("Word"), sig)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{2}, MinLength: 4, WordOrder: bigEndian})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	data := buf.String()
	if !strings.HasSuffix(data, "\x04Word\x02\x04\x02\x02") {
		t.Fatalf("unexpected method record %x", data)
	}
	for _, tail := range []string{"", "\x04", "\x04\x02", "\x04\x02\x00", "\x04\x03\x02", "\x08\x01\x02", "\x00\x02\x02"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data[:len(data)-3]+tail), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Errorf("accepted invalid length, order or effects %x", tail)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	if got := typecheck.Target.OwnershipSummaries[fn]; got.MinLength != 4 || got.WordOrder != bigEndian || !bytes.Equal(got.ReadOnly, []byte{2}) {
		t.Fatalf("changed decoder summary: %v", got)
	}
}

// The directory models enumerate the effect bytes for each method.
// Remove a canonical scheduling prefix independently of the importer.
// Each modeled signature has at most one eligible input (zero if none).
// Leave malformed prefixes in place so the effect model rejects them.
func withoutWork(data, name string, input uint64) string {
	marker := name + string(binary.AppendUvarint(nil, workMethod))
	before, rest, found := strings.Cut(data, marker)
	if !found {
		return data
	}
	take := func() uint64 {
		n, k := binary.Uvarint([]byte(rest))
		if k <= 0 || k != len(binary.AppendUvarint(nil, n)) {
			return ^uint64(0)
		}
		rest = rest[k:]
		return n
	}
	fixed, param := take(), take()
	if fixed > parallelWork || param != 0 && param != input || fixed == 0 && param == 0 {
		return data
	}
	if param != 0 {
		if scale := take(); scale == 0 || scale > parallelWork {
			return data
		}
	}
	if len(rest) == 0 || rest[0] == 0 {
		return data
	}
	return before + name + rest
}

// Each method can be omitted, mutating, or read-only. Only the second
// method carries an error result. Enumerate the valid directories
// independently of the encoder and check atomic publication on failure.
func FuzzErrorMethodDirectory(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("errmethod.test", "method")
	ptr := types.NewPtr(types.Types[types.TINT])
	method := func(name string, result *types.Type) *types.Field {
		recv := types.NewField(pos, pkg.Lookup("self"), ptr)
		sig := types.NewSignature(recv, nil, []*types.Field{types.NewField(pos, nil, result)})
		fn := ir.NewFunc(pos, pos, pkg.Lookup("T."+name), sig)
		m := types.NewField(pos, pkg.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	methods := []*types.Field{method("A", types.Types[types.TINT]), method("B", types.ErrorType)}
	header := methodMagic + string([]byte{objabi.OwnershipVersion})
	valid := make(map[string][2]int)
	for a := -1; a <= 1; a++ {
		// B has three observation modes, two scheduling effects
		// and two possible receiver access sets.
		for b := -1; b < 12; b++ {
			data := header + "\x01A"
			if a < 0 {
				data += "\x00"
			} else {
				data += string([]byte{1, byte(a)})
			}
			data += "\x01B"
			if b < 0 {
				data += "\x00"
			} else {
				kind := byte(staticErrorResult)
				if b >= 4 {
					data += string(binary.AppendUvarint(nil, ^uint64(0)-1)) + string([]byte{byte(b >> 2)})
				}
				if b&2 != 0 {
					kind |= methodSchedules
				}
				data += string([]byte{1, kind, byte(b & 1)})
			}
			valid[data] = [2]int{a, b}
			f.Add(data)
		}
	}
	f.Add(header + "\x01A\x00\x01B\x01" + string([]byte{staticErrorResult | 64, 0}))
	f.Add(header + "\x01A\x01\x01\x01B\x01\x00")
	f.Add(header + "\x01A\x00\x01B\x01\x00\x01")
	f.Add(header + "\x01A\x00\x01B\x81\x00" + string([]byte{staticErrorResult, 1}))
	f.Add(header + "\x01A" + string(binary.AppendUvarint(nil, workMethod)) + "\x08\x00\x01\x00\x01B\x00")
	f.Fuzz(func(t *testing.T, data string) {
		typecheck.Target = ir.NewPackage(true)
		plain := withoutWork(data, header+"\x01A", 0)
		want, ok := valid[withoutWork(plain, "\x01B", 0)]
		err := ReadMethodSummaries(strings.NewReader(data), methods)
		got := typecheck.Target.OwnershipSummaries
		if (err == nil) != ok || !ok && len(got) != 0 {
			t.Fatalf("accepted or partially installed %x: %v", data, err)
		}
		if !ok {
			return
		}
		for i, m := range methods {
			fact, installed := got[m.Nname.(*ir.Name).Func]
			if installed != (want[i] >= 0) || installed && (fact.ErrorResult != (i == 1) || fact.Schedules != (want[i]&2 != 0) || fact.ErrorMode != ir.OwnershipErrorMode(want[i]>>2) || !bytes.Equal(fact.ReadOnly, []byte{byte(want[i] & 1)})) {
				t.Fatalf("method %d, wrong facts for %x", i, data)
			}
		}
		var buf bytes.Buffer
		WriteMethodSummaries(&buf, methods)
		if buf.String() != data {
			t.Fatalf("changed directory %x to %x", data, buf.String())
		}
	})
}

// A receiver and a byte slice have two independent effect bits. The
// result count proof is valid only for an int first result. Enumerate
// the complete wire language for both signatures, including omission.
func FuzzReadCountDirectory(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("readcount.test", "readcount")
	makeMethod := func(first, argType *types.Type) *types.Field {
		recv := types.NewField(pos, pkg.Lookup("self"), types.NewPtr(types.Types[types.TINT]))
		arg := types.NewField(pos, pkg.Lookup("p"), argType)
		sig := types.NewSignature(recv, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, first), types.NewField(pos, nil, types.ErrorType)})
		fn := ir.NewFunc(pos, pos, pkg.Lookup("T.Read"), sig)
		m := types.NewField(pos, pkg.Lookup("Read"), sig)
		m.Nname = fn.Nname
		return m
	}
	buf := types.NewSlice(types.Types[types.TUINT8])
	word := makeMethod(types.Types[types.TINT], buf)
	wide := makeMethod(types.Types[types.TINT64], buf)
	text := makeMethod(types.Types[types.TINT], types.Types[types.TSTRING])
	header := methodMagic + string([]byte{objabi.OwnershipVersion, 4}) + "Read"
	for _, kind := range []byte{staticErrorResult | methodSchedules, boundedReadResult | methodSchedules, staticErrorResult, staticErrorResult | 1, boundedReadResult | 1, boundedReadResult | 113, boundedReadResult, staticErrorResult | 64, boundedReadResult | 64, boundedReadResult | 32, boundedReadResult | 96, boundedReadResult | 16, boundedReadResult | 112, staticErrorResult | 16, staticErrorResult | 32} {
		for bits := range byte(4) {
			f.Add(header + string([]byte{2, kind, bits}))
		}
	}
	f.Add(header + "\x00")
	f.Add(header + "\x01")
	f.Add(header + "\x82\x00" + string([]byte{boundedReadResult, 0}))
	marker := string(binary.AppendUvarint(nil, ^uint64(0)-1))
	count := string(binary.AppendUvarint(nil, ^uint64(0)-3))
	conditional := string(binary.AppendUvarint(nil, ^uint64(0)-4))
	for _, kind := range []byte{staticErrorResult, boundedReadResult, boundedReadResult | methodSchedules} {
		f.Add(header + conditional + string([]byte{2, kind, 1}))
	}
	f.Add(header + conditional + "\x00")
	for _, kind := range []byte{staticErrorResult, staticErrorResult | methodSchedules, staticErrorResult | 1, boundedReadResult} {
		for pos := range byte(3) {
			f.Add(header + count + string([]byte{pos, 2, kind, 0}))
		}
	}
	f.Add(header + count + "\x01")
	f.Add(header + count + "\x81\x00" + string([]byte{2, staticErrorResult, 0}))
	for mode := range byte(4) {
		f.Add(header + marker + string([]byte{mode}) + count + string([]byte{1, 2, staticErrorResult, 1}))
		f.Add(header + marker + string([]byte{mode, 2, boundedReadResult, 1}))
		f.Add(header + marker + string([]byte{mode, 0}))
	}
	f.Add(header + string(binary.AppendUvarint(nil, workMethod)) + "\x00\x02\x10" + string([]byte{2, staticErrorResult, 0}))
	f.Fuzz(func(t *testing.T, data string) {
		body, ok := strings.CutPrefix(withoutWork(data, header, 2), header)
		var mode byte
		if rest, found := strings.CutPrefix(body, marker); found && len(rest) > 0 {
			mode, body = rest[0], rest[1:]
			ok = ok && (mode == 1 || mode == 2)
		}
		position := 0
		if rest, found := strings.CutPrefix(body, count); found {
			ok = ok && len(rest) > 0 && rest[0] == 1
			position = 1
			if len(rest) > 0 {
				body = rest[1:]
			}
		}
		body, nonempty := strings.CutPrefix(body, conditional)
		for _, m := range []*types.Field{word, wide, text} {
			typecheck.Target = ir.NewPackage(true)
			omitted := position == 0 && mode == 0 && body == "\x00"
			want := ok && (omitted || len(body) == 3 && body[0] == 2 && (m == text && body[1]&^(1|methodSchedules) == staticErrorResult || m != text && body[1]&^(64|methodSchedules) == staticErrorResult || m == word && body[1]&^(113|methodSchedules) == boundedReadResult) && body[2] < 4)
			if nonempty {
				want = want && !omitted && m != text && body[1]&methodSchedules == 0
			}
			if position != 0 {
				want = want && m == word && len(body) == 3 && body[1]&^(methodSchedules|methodElementsOnly) == staticErrorResult
			}
			methods := []*types.Field{m}
			err := ReadMethodSummaries(strings.NewReader(data), methods)
			fact, found := typecheck.Target.OwnershipSummaries[m.Nname.(*ir.Name).Func]
			if (err == nil) != want || found != (want && !omitted) {
				t.Fatalf("%s: directory %x, got %v, found %t, want valid %t", m.Type, data, err, found, want)
			}
			if !want {
				continue
			}
			if found && (fact.SchedulesNonempty != nonempty || fact.CountParam != position || !fact.ErrorResult || byte(fact.ErrorMode) != mode || fact.Schedules != (body[1]&methodSchedules != 0) || fact.CountAllLengths != (body[1]&1 != 0) || fact.BoundedRead != (body[1]&128 != 0) || fact.FiniteRead != (body[1]&32 != 0) || fact.ProgressRead != (body[1]&16 != 0) || fact.ElementsOnly != (body[1]&64 != 0) || !bytes.Equal(fact.ReadOnly, []byte{body[2]})) {
				t.Fatalf("wrong facts for %x", data)
			}
			var encoded bytes.Buffer
			WriteMethodSummaries(&encoded, methods)
			if encoded.String() != data {
				t.Fatalf("directory changed from %x to %x", data, encoded.Bytes())
			}
		}
	})
}

func sliceTestMethod() *types.Field {
	pos := src.NoXPos
	pkg := types.NewPkg("slice.test", "slice")
	receiver := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Bytes")))
	receiver.SetUnderlying(types.NewSlice(types.Types[types.TUINT8]))
	recv := types.NewField(pos, pkg.Lookup("b"), receiver)
	sig := types.NewSignature(recv, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Bytes.Touch"), sig)
	m := types.NewField(pos, pkg.Lookup("Touch"), sig)
	m.Nname = fn.Nname
	return m
}

// Length-only access and mutability are independent. A method that
// writes an element can still be insensitive to capacity.
func TestSliceMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	m := sliceTestMethod()
	fn := m.Nname.(*ir.Name).Func
	methods := []*types.Field{m}
	for _, only := range []bool{true, false} {
		for _, read := range []byte{0, 1} {
			typecheck.Target = ir.NewPackage(true)
			saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{read}, ElementsOnly: only})
			var buf bytes.Buffer
			WriteMethodSummaries(&buf, methods)
			data := buf.String()
			typecheck.Target = ir.NewPackage(true)
			if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
				t.Fatal(err)
			}
			fact := typecheck.Target.OwnershipSummaries[fn]
			if fact.ElementsOnly != only || !bytes.Equal(fact.ReadOnly, []byte{read}) {
				t.Fatalf("receiver facts changed, got %+v, want elementsOnly=%v, readOnly=%d", fact, only, read)
			}
			for _, tail := range []string{"", "\x00", "\x02\x00", "\xff\x01", "\x01\x02", "\x00\x00\x00"} {
				typecheck.Target = ir.NewPackage(true)
				if err := ReadMethodSummaries(strings.NewReader(data[:len(data)-2]+tail), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
					t.Fatalf("accepted invalid receiver facts %x", tail)
				}
			}
		}
	}
}

// The method has exactly five encodings: omitted, or the Cartesian
// product of its capacity and read-only flags. Derive this set without
// using the encoder and require exact round trips.
func FuzzSliceMethodDirectory(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	m := sliceTestMethod()
	fn := m.Nname.(*ir.Name).Func
	methods := []*types.Field{m}
	header := methodMagic + string([]byte{objabi.OwnershipVersion}) + "\x05Touch"
	for _, suffix := range []string{"\x00", "\x01\x00\x00", "\x01\x00\x01", "\x01\x01\x00", "\x01\x01\x01", "\x01\x02\x00", "\x01\x00", "\x00\x00"} {
		f.Add(header + suffix)
	}
	f.Add(header + string(binary.AppendUvarint(nil, workMethod)) + "\x01\x01\x40\x01\x01\x01")
	f.Fuzz(func(t *testing.T, data string) {
		typecheck.Target = ir.NewPackage(true)
		suffix, found := strings.CutPrefix(withoutWork(data, header, 1), header)
		omitted := suffix == "\x00"
		valid := found && (omitted || len(suffix) == 3 && suffix[0] == 1 && suffix[1] <= 1 && suffix[2] <= 1)
		err := ReadMethodSummaries(strings.NewReader(data), methods)
		facts := typecheck.Target.OwnershipSummaries
		if (err == nil) != valid || (!valid || omitted) && len(facts) != 0 {
			t.Fatalf("invalid outcome for %x: %v, %d summaries", data, err, len(facts))
		}
		if !valid {
			return
		}
		if !omitted {
			fact, ok := facts[fn]
			if !ok || fact.ElementsOnly != (suffix[1] == 1) || !bytes.Equal(fact.ReadOnly, []byte{suffix[2]}) {
				t.Fatalf("wrong facts for %x: %+v", data, fact)
			}
		}
		var buf bytes.Buffer
		WriteMethodSummaries(&buf, methods)
		if buf.String() != data {
			t.Fatalf("wrote %x for %x", buf.Bytes(), data)
		}
	})
}

// Mix an optional method with a regular effect record. A malformed
// suffix must leave neither an effect nor a request to read a body.
func FuzzOptionalMethodDirectory(f *testing.F) {
	initReleaseTestTypes()
	prev := typecheck.Target
	f.Cleanup(func() { typecheck.Target = prev })
	pos := src.NoXPos
	pkg := types.NewPkg("optional.test", "optional")
	word := types.Types[types.TINT]
	recv := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Sink")))
	recv.SetUnderlying(word)
	iface := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Source")))
	iface.SetUnderlying(types.NewInterface([]*types.Field{types.NewField(pos, pkg.Lookup("Read"), types.NewSignature(types.FakeRecv(), nil, nil))}))
	types.CalcSize(iface)
	method := func(name string, arg *types.Type) *types.Field {
		r := types.NewField(pos, pkg.Lookup("s"), recv)
		p := types.NewField(pos, pkg.Lookup("x"), arg)
		sig := types.NewSignature(r, []*types.Field{p}, nil)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Sink."+name), sig)
		m := types.NewField(pos, pkg.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	a, b := method("A", iface), method("B", types.NewPtr(word))
	methods := []*types.Field{a, b}
	fnA, fnB := a.Nname.(*ir.Name).Func, b.Nname.(*ir.Name).Func
	header := methodMagic + string([]byte{objabi.OwnershipVersion, 1, 'A'})
	for _, body := range []string{"\x00\x01B\x00", "\x01\x01B\x00", "\x00\x01B\x02\x00", "\x01\x01B\x02\x02", "\x02\x01B\x00", "\x81\x00\x01B\x00", "\x01\x01B\x02\x03"} {
		f.Add(header + body)
	}
	f.Add(header + "\x01\x01B" + string(binary.AppendUvarint(nil, workMethod)) + "\x01\x01\x40\x02\x02")
	f.Fuzz(func(t *testing.T, data string) {
		body, ok := strings.CutPrefix(withoutWork(data, "\x01B", 1), header)
		valid := ok && len(body) >= 4 && body[0] <= 1 && body[1:3] == "\x01B" && (body[3:] == "\x00" || body[3:] == "\x02\x00" || body[3:] == "\x02\x02")
		typecheck.Target = ir.NewPackage(true)
		err := ReadMethodSummaries(strings.NewReader(data), methods)
		wantTemplate := valid && body[0] == 1
		wantSummary := valid && body[3] == 2
		templates, facts := typecheck.Target.OwnershipTemplates, typecheck.Target.OwnershipSummaries
		_, published := facts[fnB]
		if (err == nil) != valid || templates[fnA] != wantTemplate || templates[fnB] || published != wantSummary {
			t.Fatalf("directory %x: %v, templates %v, effects %v", data, err, templates, facts)
		}
		if _, ok := facts[fnA]; ok {
			t.Fatal("template has callable summary")
		}
		if valid {
			var buf bytes.Buffer
			WriteMethodSummaries(&buf, methods)
			if buf.String() != data {
				t.Fatalf("changed %x to %x", data, buf.Bytes())
			}
		}
	})
}

func TestRecordResetDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	p := types.NewPkg("reset.test", "reset")
	pos := src.NoXPos
	text := types.Types[types.TSTRING]
	typ := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, p.Lookup("R")))
	typ.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, p.Lookup("s"), text)}))
	types.CalcSize(typ)
	recv := types.NewField(pos, p.Lookup("r"), types.NewPtr(typ))
	sig := types.NewSignature(recv, []*types.Field{types.NewField(pos, p.Lookup("input"), text)}, nil)
	fn := ir.NewFunc(pos, pos, p.Lookup("R.Reset"), sig)
	method := types.NewField(pos, p.Lookup("Reset"), sig)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	markTemplate(typecheck.Target, fn)
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	header := methodMagic + string([]byte{objabi.OwnershipVersion, 5}) + "Reset"
	if buf.String() != header+"\x01" {
		t.Fatalf("invalid replacement record %x", buf.String())
	}
	for _, tail := range []string{"", "\x81\x00", "\x01\x00", "\x02", "\x03"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(header+tail), methods); err == nil || len(typecheck.Target.OwnershipTemplates) != 0 || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted invalid template record %x: %v", tail, err)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(buf.String()), methods); err != nil || !typecheck.Target.OwnershipTemplates[fn] || len(typecheck.Target.OwnershipSummaries) != 0 {
		t.Fatalf("template must request the body without publishing a callable method: %v", err)
	}
}

// Omission of a marker method in a reduced archive cannot shift the
// certificate for the next method, even if they have identical types.
func TestMarkerDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("marker.test", "marker")
	receiver := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Order")))
	receiver.SetUnderlying(types.NewStruct(nil))
	method := func(name string) *types.Field {
		recv := types.NewField(pos, nil, receiver)
		result := types.NewField(pos, nil, types.Types[types.TSTRING])
		sig := types.NewSignature(recv, nil, []*types.Field{result})
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Order."+name), sig)
		m := types.NewField(pos, pkg.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	a, b := method("A"), method("B")
	methods := []*types.Field{a, b}
	fn := b.Nname.(*ir.Name).Func
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{0}})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	data := buf.String()
	want := methodMagic + string([]byte{objabi.OwnershipVersion}) + "\x01A\x00\x01B\x01\x00"
	if data != want {
		t.Fatalf("got directory %x, want %x", data, want)
	}
	for i := range len(data) {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data[:i]), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted or published a truncated directory at byte %d", i)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	facts := typecheck.Target.OwnershipSummaries
	if len(facts) != 1 || !bytes.Equal(facts[fn].ReadOnly, []byte{0}) {
		t.Fatal("marker summary bound to wrong declaration")
	}
}

// A checked receiver can have a buffer as well as an explicit slice
// argument. Their capacity effects travel independently in the archive.
func TestBufferMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	p := types.NewPkg("buffer.test", "buffer")
	buf := types.NewSlice(types.Types[types.TUINT8])
	typ := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, p.Lookup("Reader")))
	typ.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, p.Lookup("src"), buf)}))
	recv := types.NewField(pos, p.Lookup("r"), types.NewPtr(typ))
	arg := types.NewField(pos, p.Lookup("dst"), buf)
	sig := types.NewSignature(recv, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, types.Types[types.TINT]), types.NewField(pos, nil, types.ErrorType)})
	fn := ir.NewFunc(pos, pos, p.Lookup("Reader.Read"), sig)
	m := types.NewField(pos, p.Lookup("Read"), sig)
	m.Nname = fn.Nname
	methods := []*types.Field{m}
	for _, receiver := range []bool{false, true} {
		for _, argument := range []bool{false, true} {
			typecheck.Target = ir.NewPackage(true)
			saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ErrorResult: true, ReceiverElementsOnly: receiver, ElementsOnly: argument, ReadOnly: []byte{0}, ReceiverFields: []byte{1}})
			var out bytes.Buffer
			WriteMethodSummaries(&out, methods)
			typecheck.Target = ir.NewPackage(true)
			if err := ReadMethodSummaries(strings.NewReader(out.String()), methods); err != nil {
				t.Fatal(err)
			}
			got := typecheck.Target.OwnershipSummaries[fn]
			if got.ElementsOnly != argument || got.ReceiverElementsOnly != receiver {
				t.Fatalf("receiver %t, argument %t: %+v", receiver, argument, got)
			}
			// The two bitmaps follow the receiver capacity byte.
			data := out.Bytes()
			data[len(data)-3] = 2
			typecheck.Target = ir.NewPackage(true)
			if err := ReadMethodSummaries(strings.NewReader(string(data)), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
				t.Fatalf("accepted corrupt buffer flag in %x", data)
			}
		}
	}
}

// A field-access template and a zero-argument callable method have the
// same Go signature. Only the latter supplies a checked result contract.
func TestRecordAccessDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	p := types.NewPkg("access.test", "access")
	typ := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, p.Lookup("R")))
	typ.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, p.Lookup("err"), types.ErrorType)}))
	types.CalcSize(typ)
	method := func(name string, params ...*types.Field) *types.Field {
		recv := types.NewField(pos, p.Lookup("r"), types.NewPtr(typ))
		sig := types.NewSignature(recv, params, []*types.Field{types.NewField(pos, nil, types.ErrorType)})
		fn := ir.NewFunc(pos, pos, p.Lookup("R."+name), sig)
		m := types.NewField(pos, p.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	methods := []*types.Field{method("Take"), method("Other"), method("Replace",
		types.NewField(pos, p.Lookup("n"), types.Types[types.TINT]),
		types.NewField(pos, p.Lookup("e"), types.ErrorType))}
	take, other := methods[0].Nname.(*ir.Name).Func, methods[1].Nname.(*ir.Name).Func
	typecheck.Target = ir.NewPackage(true)
	replace := methods[2].Nname.(*ir.Name).Func
	markTemplate(typecheck.Target, take)
	markTemplate(typecheck.Target, replace)
	saveSummary(typecheck.Target, other, ir.OwnershipSummary{ErrorResult: true, ReadOnly: []byte{0}, ReceiverFields: []byte{1}})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	data := buf.String()
	for i := range len(data) {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data[:i]), methods); err == nil || len(typecheck.Target.OwnershipTemplates) != 0 || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("published incomplete directory at byte %d: %v", i, err)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	if !typecheck.Target.OwnershipTemplates[take] || !typecheck.Target.OwnershipTemplates[replace] || typecheck.Target.OwnershipTemplates[other] || typecheck.Target.OwnershipSummaries[take].ErrorResult || !typecheck.Target.OwnershipSummaries[other].ErrorResult {
		t.Fatal("confused template and callable method")
	}

	// Even a well-formed callable entry cannot certify a method
	// taking an error. Only the checked body may consume that input.
	marker := string(binary.AppendUvarint(nil, recordAccessTemplate))
	header, ok := strings.CutSuffix(data, marker+"\x03")
	if !ok {
		t.Fatal("missing record template marker")
	}
	for _, code := range []string{marker + "\x01", marker + "\x02", marker + "\x04", string([]byte{3, staticErrorResult, 0, 1})} {
		typecheck.Target = ir.NewPackage(true)
		forged := header + code
		if err := ReadMethodSummaries(strings.NewReader(forged), methods); err == nil ||
			len(typecheck.Target.OwnershipTemplates) != 0 || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("published invalid record input %x: %v", code, err)
		}
	}
}

func TestAppendMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("append.test", "append")
	order := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Order")))
	order.SetUnderlying(types.NewStruct(nil))
	receiver := types.NewField(pos, pkg.Lookup("o"), order)
	buf := types.NewSlice(types.Types[types.TUINT32])
	arg := types.NewField(pos, pkg.Lookup("b"), buf)
	signature := func(result *types.Type) *types.Type {
		return types.NewSignature(receiver, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, result)})
	}
	// The directory describes the checked implementation. The importer
	// initially has only the original slice-returning signature.
	source := signature(buf)
	lowered := signature(types.Types[types.TINT])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Order.Put"), lowered)
	method := types.NewField(pos, pkg.Lookup("Put"), source)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{AppendWriter: true, MinLength: 4, ReadOnly: []byte{0}})
	var data bytes.Buffer
	WriteMethodSummaries(&data, methods)
	fn.Nname.SetType(source)
	header, ok := strings.CutSuffix(data.String(), "\x04\xff\x00")
	if !ok {
		t.Fatalf("unexpected writer encoding %x", data.Bytes())
	}
	for _, tail := range []string{"", "\x04", "\x04\xff", "\x00\xff\x00", "\x21\xff\x00", "\x04\x01\x00", "\x04\xff\x02", "\x04\xff\x01", "\x04\xff\x00\x00"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(header+tail), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Errorf("accepted malformed append writer %x", tail)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data.String()), methods); err != nil {
		t.Fatal(err)
	}
	if fact := typecheck.Target.OwnershipSummaries[fn]; !fact.AppendWriter || fact.MinLength != 4 || !bytes.Equal(fact.ReadOnly, []byte{0}) {
		t.Fatalf("imported %+v", fact)
	}
	fn.Nname.SetType(lowered)
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data.String()), methods); err == nil {
		t.Fatal("accepted append contract as an input prefix")
	}
}

// A pure field projection does not imply the method can be called.
// Read an omitted body, checking the type and the canonical field index
// before making the projection available to other packages.
func TestUnwrapDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("unwrap.test", "unwrap")
	cause := types.NewField(pos, pkg.Lookup("Cause"), types.ErrorType)
	record := types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("Code"), types.Types[types.TINT]), cause})
	recv := types.NewField(pos, pkg.Lookup("self"), types.NewPtr(record))
	sig := types.NewSignature(recv, nil, []*types.Field{types.NewField(pos, nil, types.ErrorType)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("(*Fault).Unwrap"), sig)
	m := types.NewField(pos, pkg.Lookup("Unwrap"), sig)
	m.Nname = fn.Nname
	methods := []*types.Field{m}
	typecheck.Target = ir.NewPackage(true)
	saveUnwrap(typecheck.Target, fn, cause)
	var data bytes.Buffer
	WriteMethodSummaries(&data, methods)
	header, ok := strings.CutSuffix(data.String(), "\x02\x00")
	if !ok {
		t.Fatalf("unexpected projection %x", data.Bytes())
	}
	for _, tail := range []string{"", "\x01\x00", "\x02", "\x03\x00", "\x82\x00\x00", "\x02\x00\x00"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(header+tail), methods); err == nil || len(typecheck.Target.OwnershipUnwrap) != 0 {
			t.Errorf("accepted invalid projection %x", tail)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data.String()), methods); err != nil {
		t.Fatal(err)
	}
	if typecheck.Target.OwnershipUnwrap[fn] != cause || len(typecheck.Target.OwnershipSummaries) != 0 {
		t.Fatal("wrong method or field proof")
	}
}

// A mixed receiver has a capacity flag before its effects. The previous
// format omitted that byte, which could shift the remaining field bits.
func TestMixedReceiverDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	pkg := types.NewPkg("mixed.test", "mixed")
	receiver := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Window")))
	receiver.SetUnderlying(types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("label"), types.Types[types.TSTRING]),
		types.NewField(pos, pkg.Lookup("data"), types.NewSlice(types.Types[types.TUINT8])),
	}))
	types.CalcSize(receiver)
	recv := types.NewField(pos, pkg.Lookup("w"), receiver.PtrTo())
	sig := types.NewSignature(recv, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Window.Step"), sig)
	method := types.NewField(pos, pkg.Lookup("Step"), sig)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{ReadOnly: []byte{0}, ReceiverElementsOnly: true, ReceiverFields: []byte{3}})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	header := methodMagic + string([]byte{objabi.OwnershipVersion, 4}) + "Step"
	if buf.String() != header+"\x01\x01\x00\x03" {
		t.Fatalf("unexpected receiver summary %x", buf.Bytes())
	}
	for _, data := range []string{
		methodMagic + string([]byte{objabi.OwnershipVersion - 1}) + buf.String()[len(methodMagic)+1:],
		header + "\x01\x00\x03", header + "\x01\x02\x00\x03", header + "\x01\x01\x00\x04",
	} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(data), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted stale or malformed receiver summary %x", data)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(buf.String()), methods); err != nil {
		t.Fatal(err)
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if !fact.ReceiverElementsOnly || !bytes.Equal(fact.ReceiverFields, []byte{3}) {
		t.Fatalf("lost receiver facts %+v", fact)
	}
}

// An optional work estimate cannot change the parameter numbering of
// the following method record, even when the receiver is the input.
func TestMethodWork(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	method := sliceTestMethod()
	methods := []*types.Field{method}
	fn := method.Nname.(*ir.Name).Func
	work := ir.OwnershipWork{Work: 1, WorkParam: 1, WorkScale: 64}
	typecheck.Target = ir.NewPackage(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{OwnershipWork: work, ReadOnly: []byte{1}, ElementsOnly: true})
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	start := methodMagic + string([]byte{objabi.OwnershipVersion, 5}) + "Touch" + string(binary.AppendUvarint(nil, workMethod))
	const tail = "\x01\x01\x01"
	if buf.String() != start+"\x01\x01\x40"+tail {
		t.Fatalf("work metadata %x", buf.Bytes())
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(buf.String()), methods); err != nil {
		t.Fatal(err)
	}
	fact := typecheck.Target.OwnershipSummaries[fn]
	if fact.OwnershipWork != work || !fact.ElementsOnly || !bytes.Equal(fact.ReadOnly, []byte{1}) {
		t.Fatalf("changed method effects %+v", fact)
	}
	for _, bad := range []string{"", "\x00\x00" + tail, "\x01\x02\x40" + tail, "\x01\x01\x00" + tail, "\x01\x01\x40\x00", "\x01\x01\x40" + tail + "\x00"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(start+bad), methods); err == nil || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted invalid method metadata %x", bad)
		}
	}
}

// A projection can share its signature with a constructor. Only the
// original body determines which field, if any, supplies the result.
func TestLinkDirectory(t *testing.T) {
	initReleaseTestTypes()
	prev := typecheck.Target
	defer func() { typecheck.Target = prev }()
	pos := src.NoXPos
	p := types.NewPkg("link.test", "link")
	word := types.NewPtr(types.Types[types.TINT])
	typ := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, p.Lookup("Node")))
	typ.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, p.Lookup("data"), word)}))
	types.CalcSize(typ)
	method := func(name string) *types.Field {
		recv := types.NewField(pos, p.Lookup("n"), types.NewPtr(typ))
		sig := types.NewSignature(recv, nil, []*types.Field{types.NewField(pos, nil, word)})
		fn := ir.NewFunc(pos, pos, p.Lookup("Node."+name), sig)
		m := types.NewField(pos, p.Lookup(name), sig)
		m.Nname = fn.Nname
		return m
	}
	methods := []*types.Field{method("Missing"), method("Load")}
	project := methods[1].Nname.(*ir.Name).Func
	typecheck.Target = ir.NewPackage(true)
	markTemplate(typecheck.Target, project)
	var buf bytes.Buffer
	WriteMethodSummaries(&buf, methods)
	marker := string(binary.AppendUvarint(nil, recordAccessTemplate))
	header, ok := strings.CutSuffix(buf.String(), marker+"\x01")
	if !ok {
		t.Fatal("missing link template marker")
	}
	for _, suffix := range []string{"", marker, marker + "\x00", marker + "\x02", marker + "\x01\x00", "\x01\x00"} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(header+suffix), methods); err == nil || len(typecheck.Target.OwnershipTemplates) != 0 || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("accepted invalid projection %x: %v", suffix, err)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(buf.String()), methods); err != nil {
		t.Fatal(err)
	}
	if !typecheck.Target.OwnershipTemplates[project] || len(typecheck.Target.OwnershipTemplates) != 1 || len(typecheck.Target.OwnershipSummaries) != 0 {
		t.Fatal("only Load should request a body, neither method is callable")
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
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
	typecheck.Target = &ir.Package{}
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
		typecheck.Target = &ir.Package{}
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
	typecheck.Target = &ir.Package{}
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil {
		t.Fatal(err)
	}
	got := typecheck.Target.OwnershipSummaries
	if len(got) != 2 || !bytes.Equal(got[fnA].ReadOnly, []byte{1}) || !bytes.Equal(got[fnB].ReadOnly, []byte{2}) {
		t.Fatal("method facts changed on import")
	}

	// An omitted body occupies its ordinal but contributes no facts.
	for _, keepB := range []bool{false, true} {
		typecheck.Target = &ir.Package{}
		if keepB {
			saveSummary(typecheck.Target, fnB, got[fnB])
		}
		buf.Reset()
		WriteMethodSummaries(&buf, methods)
		typecheck.Target = &ir.Package{}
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

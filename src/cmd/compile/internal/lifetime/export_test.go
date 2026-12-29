// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"unsafe"

	"cmd/compile/internal/ir"
)

// flat returns the part of a summary that other packages get, as text.
func flat(sum *summary) string {
	c := *sum
	c.types, c.out = nil, nil
	return fmt.Sprintf("%+v", c)
}

// declared returns the functions of p that have a summary, but no closures.
func declared(p *program) (fns []*ir.Func) {
	for _, r := range p.order {
		if r.solved != nil && len(r.fn.ClosureVars) == 0 {
			fns = append(fns, r.fn)
		}
	}
	return fns
}

// scramble sets all fields of v, a part of a summary, to random values. Sets
// become subsets of inputs, or in a field called with of results.
func scramble(rnd *rand.Rand, v reflect.Value, inputs, results uint64) {
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Field(i)
			f = reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
			switch v.Type().Field(i).Name {
			case "params", "types", "out":
			case "with":
				f.SetUint(rnd.Uint64() & rnd.Uint64() & results)
			default:
				scramble(rnd, f, inputs, results)
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			scramble(rnd, v.Index(i), inputs, results)
		}
	case reflect.Bool:
		v.SetBool(rnd.Intn(2) == 0)
	case reflect.Uint32:
		v.SetUint(rnd.Uint64() & rnd.Uint64() & (1<<numCauses - 1))
	case reflect.Uint64:
		v.SetUint(rnd.Uint64() & rnd.Uint64() & inputs)
	default:
		panic(fmt.Sprintf("field of type %v", v.Type()))
	}
}

// TestExport checks that a decoded summary has everything that was encoded,
// and that nothing else can be decoded.
func TestExport(t *testing.T) {
	p := analyze(load(t))
	rnd := rand.New(rand.NewSource(1))
	fns := declared(p)
	for _, fn := range fns {
		sum := p.results[fn].solved.effect
		check := func() (data string) {
			t.Helper()
			data = encode(&sum)
			if got, err := decode(data, fn.Type(), p.layouts); err != nil {
				t.Fatalf("%v: %v", fn, err)
			} else if flat(got) != flat(&sum) {
				t.Fatalf("%v:\n%s after decoding\n%s before", fn, flat(got), flat(&sum))
			}
			return data
		}
		rejected := func(what, data string) {
			t.Helper()
			if got, err := decode(data, fn.Type(), p.layouts); err == nil {
				t.Errorf("%v: %s: decoded %q as %s", fn, what, data, flat(got))
			}
		}
		check()

		all, words := wordSet(len(sum.inputs))|1<<unknownInput, wordSet(len(sum.results))
		sum.inputs, sum.results = make([]inputEffect, len(sum.inputs)), make([]resultEffect, len(sum.results))
		scramble(rnd, reflect.ValueOf(&sum).Elem(), all, words)
		data := check()
		for n := range data {
			rejected("too short", data[:n])
		}
		rejected("too long", data+"\x00")
		rejected("another version", string(rune(data[0]+1))+data[1:])

		// Sets with members that the signature does not have, and causes that
		// do not exist.
		if n := len(sum.inputs); n > 0 && n < lastInput {
			e := &sum.inputs[rnd.Intn(n)][rnd.Intn(2)]
			for _, set := range []*uint64{&e.into, &e.within} {
				old := *set
				*set |= inputBit(int32(n))
				rejected("no such input", encode(&sum))
				*set = old
			}
			old := e.causes
			e.causes |= 1 << numCauses
			rejected("no such cause", encode(&sum))
			e.causes = old
		}
		if n := len(sum.results); n > 0 && n < lastInput {
			r := &sum.results[rnd.Intn(n)]
			old := r.with
			r.with |= inputBit(int32(n))
			rejected("no such result", encode(&sum))
			r.with = old
			if n := len(sum.inputs); n < lastInput {
				for _, set := range []*uint64{&r.inputs[rnd.Intn(2)], &r.keeps.inputs[rnd.Intn(2)]} {
					old := *set
					*set |= inputBit(int32(n))
					rejected("no such input", encode(&sum))
					*set = old
				}
			}
		}

		// Other bytes are either rejected or what encode returns.
		for i := range data {
			wrong := []byte(data)
			wrong[i] ^= 1 << rnd.Intn(8)
			if got, err := decode(string(wrong), fn.Type(), p.layouts); err == nil && encode(got) != string(wrong) {
				t.Errorf("%v: decoded %q, which encode writes as %q", fn, wrong, encode(got))
			}
		}
	}
	t.Logf("%d functions", len(fns))
}

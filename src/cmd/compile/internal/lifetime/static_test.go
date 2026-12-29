// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/obj"
	"cmd/internal/objabi"
)

// The compiler translates a generic function once for all type arguments of
// the same shape. All pointers have one shape, so the type of an expression
// in such a function does not tell what the type argument is. The function
// gets a dictionary for that: read-only data with the addresses of type
// descriptors, of methods, and of the dictionaries for the functions that it
// calls. The interpreter and the machine follow these addresses to the
// symbols that the front end has put there.

// staticData returns the read-only data of a symbol.
func staticData(s *obj.LSym) *memory { return &memory{kind: memStatic, data: s} }

// readOnly returns the symbol of v if v is a variable that nothing can
// change, or nil. The program itself has no such variables.
func readOnly(v *ir.Name) *obj.LSym {
	if v.Class == ir.PEXTERN {
		if s := v.Linksym(); s.Type == objabi.SRODATA {
			return s
		}
	}
	return nil
}

// Package walk puts constants for which it needs an address in read-only data,
// too. The graphs leave them out, but the interpreter needs the values.

// isConstant reports whether n is such a constant.
func isConstant(n ir.Node) bool {
	switch n := n.(type) {
	case *ir.Name:
		return readOnly(n) != nil && strings.HasPrefix(n.Sym().Name, obj.StaticNamePrefix)
	case *ir.LinksymOffsetExpr:
		return n.Linksym == ir.Syms.ZeroVal
	}
	return false
}

// constantIn returns the constant of type t in the data of s.
func constantIn(s *obj.LSym, t *types.Type) *memory {
	m := &memory{kind: memStatic, shape: shapeOf(t), count: 1, words: zero(t)}
	if t.IsInteger() || t.IsBoolean() {
		var b [8]byte
		copy(b[:], s.P[:min(int64(len(s.P)), t.Size())])
		x := int64(binary.LittleEndian.Uint64(b[:]))
		if m.basic = strconv.FormatInt(x, 10); t.IsBoolean() {
			m.basic = strconv.FormatBool(x != 0)
		}
	}
	m.read(s, 0, t, 0, 0)
	return m
}

// read sets the words of m that belong to a value of type t from the data of
// s. The first word is number w, in the given element.
func (m *memory) read(s *obj.LSym, off int64, t *types.Type, w, elem int32) {
	// address returns the symbol whose address is at off.
	address := func(off int64) *obj.LSym {
		for _, r := range s.R {
			if int64(r.Off) == off {
				return r.Sym
			}
		}
		return nil
	}
	switch {
	case t.IsStruct():
		for _, f := range t.Fields() {
			m.read(s, off+f.Offset, f.Type, w, elem)
			w += int32(len(shapeOf(f.Type)))
		}
	case t.IsArray():
		n := t.NumElem()
		for i := range n {
			m.read(s, off+i*t.Elem().Size(), t.Elem(), w, elem*int32(n)+int32(i))
		}
	case t.IsString():
		if text := address(off); text != nil {
			size := binary.LittleEndian.Uint64(s.P[off+int64(types.PtrSize):])
			m.at(w, elem, 1)[0].text = string(text.P[:size])
		}
	case t.IsInterface():
		if word := address(off); word != nil {
			typ := pointer{mem: staticData(word)}.describes()
			x := pointer{typ: typ}
			if data := address(off + int64(types.PtrSize)); data != nil {
				x = constantIn(data, typ).boxed(typ)
			}
			m.at(w, elem, 1)[0] = x
		}
	case t.HasPointers():
		if address(off) != nil {
			panic(fmt.Sprintf("%v has an address of type %v", s, t))
		}
	}
}

// boxed returns an interface with the constant in m, which has type t.
func (m *memory) boxed(t *types.Type) pointer {
	switch {
	case types.IsDirectIface(t):
		return pointer{typ: t} // only nil is constant
	case t.IsString():
		return pointer{typ: t, text: m.words[0].text}
	case t.IsInteger(), t.IsBoolean():
		return pointer{typ: t, text: m.basic}
	}
	return pointer{typ: t, mem: m}
}

// mapLit creates the map for the literal n. The entries that are still in it
// are constants. Package walk has made assignments of the others.
func (w *world) mapLit(n *ir.CompLitExpr) *memory {
	m := w.table(memMap, n.Type())
	in := &interpreter{world: newWorld()}
	for _, x := range n.List {
		x := x.(*ir.KeyExpr)
		e := w.entry(m)
		copy(e.words, in.value(nil, x.Key))
		copy(e.words[m.keyWords():], in.value(nil, x.Value))
	}
	return m
}

// target returns the symbol whose address is in the word of read-only data
// that p refers to.
func (p pointer) target() *obj.LSym {
	if p.mem == nil || p.mem.kind != memStatic {
		panic("not read-only data")
	}
	for _, r := range p.mem.data.R {
		if r.Off == p.elem*int32(types.PtrSize) && r.Add == 0 {
			return r.Sym
		}
	}
	panic(fmt.Sprintf("no address in word %d of %v", p.elem, p.mem.data))
}

// describes returns the type that p, the address of a type descriptor or of
// the method table for a type and an interface, stands for.
func (p pointer) describes() *types.Type {
	if p.mem != nil && p.mem.kind == memStatic {
		if info := p.mem.data.TypeInfo(); info != nil {
			return info.Type.(*types.Type)
		}
		if info := p.mem.data.ItabInfo(); info != nil {
			return info.Type.(*types.Type)
		}
	}
	panic("not the address of a type")
}

// function returns the function whose address is in the word that p refers
// to. A pointer to such a word is a function value.
func (p pointer) function() *ir.Func {
	if functions == nil {
		functions = make(map[*obj.LSym]*ir.Func)
		for _, fn := range typecheck.Target.Funcs {
			functions[fn.Linksym()] = fn
		}
	}
	s := p.target()
	fn := functions[s]
	if fn == nil {
		_, name, _ := strings.Cut(s.Name, ".")
		fn = helpers["lib."+name] // see loadSplit
	}
	if fn == nil {
		panic(fmt.Sprintf("the package does not have function %v", s))
	}
	return fn
}

// functions has the functions of the program by symbol.
var functions map[*obj.LSym]*ir.Func

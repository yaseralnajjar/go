// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"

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
		panic(fmt.Sprintf("the package does not have function %v", s))
	}
	return fn
}

// functions has the functions of the program by symbol.
var functions map[*obj.LSym]*ir.Func

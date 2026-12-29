// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Ry_names looks for the names of second forms where people and tools see names.
package main

import (
	"bytes"
	"debug/dwarf"
	"debug/elf"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"

	"progs/live"
	lib "progs/ry_lib"
)

type box[T any] struct{ p *T }

var stack string

//go:noinline
func (b *box[T]) get() *T { stack = string(debug.Stack()); return b.p }

//go:noinline
func fails(n *lib.Node) *lib.Node {
	pc, _, _, _ := runtime.Caller(0)
	entry := runtime.FuncForPC(pc).Entry()
	live.Check(runtime.FuncForPC(entry).Name() == "main.fails", "entry")
	return n.Next.Next.Next
}

//go:noinline
func spin(b *box[int], n int) *int {
	x := 0
	for i := range n {
		x += i ^ x
	}
	if x == 1 {
		return nil
	}
	return b.p
}

func main() {
	v := 1
	b := &box[int]{&v}
	live.Check(*b.get() == 1, "value")
	live.Check(!strings.Contains(stack, "·lent") && strings.Contains(stack, "main.(*box[...]).get("), stack)
	func() {
		defer func() {
			live.Check(recover() != nil, "no panic")
			s := string(debug.Stack())
			live.Check(!strings.Contains(s, "·lent") && strings.Contains(s, "main.fails("), s)
		}()
		_ = fails(lib.Chain(1, 1)).V
	}()

	var prof bytes.Buffer
	pprof.StartCPUProfile(&prof)
	for range 20 {
		live.Check(*spin(b, 20_000_000) == 1, "spin")
	}
	pprof.StopCPUProfile()

	exe, err := os.Executable()
	live.Check(err == nil, "executable")
	f, err := elf.Open(exe)
	live.Check(err == nil, "elf")
	syms, err := f.Symbols()
	n := 0
	for _, s := range syms {
		if strings.Contains(s.Name, "·lent") && strings.HasPrefix(s.Name, "main.") {
			n++
			fmt.Println("symbol", s.Name)
		}
	}
	fmt.Println("symbols of main:", n, err)
	d, err := f.DWARF()
	if err != nil {
		fmt.Println("no DWARF:", err)
		return
	}
	r := d.Reader()
	n = 0
	for {
		e, err := r.Next()
		if e == nil || err != nil {
			break
		}
		if name, _ := e.Val(dwarf.AttrName).(string); e.Tag == dwarf.TagSubprogram && strings.HasPrefix(name, "main.") {
			low, _ := e.Val(dwarf.AttrLowpc).(uint64)
			fmt.Printf("DWARF %s %#x\n", name, low)
		}
	}
}

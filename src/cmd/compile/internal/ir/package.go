// Copyright 2020 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

import "cmd/compile/internal/types"

// OwnershipClosure describes a local function value used only in direct calls.
// Escape analysis still sees the original literal and all of its uses.
type OwnershipClosure struct {
	Name       *Name
	Definition *AssignStmt
	Literal    *ClosureExpr
	Calls      []*CallExpr
	// Captures freezes the ABI order for closures with a borrowed pointer.
	Captures []OwnershipCapture
	// The backend records its result here before the serial object writer runs.
	BorrowSSAError string
}

type OwnershipCapture struct {
	Inner, Outer *Name
	Type         *types.Type
}

// OwnershipSubdict identifies a direct generic call's hidden argument as a
// load from the caller's subdictionary section. The unified reader resolves
// the target and slot together while it still has the dictionary layout.
type OwnershipSubdict struct {
	Argument       Node
	Formal, Target *Name
	Slot           int64
}

// A Package holds information about the package being compiled.
type Package struct {
	OwnershipSubdicts      map[*CallExpr]OwnershipSubdict
	OwnershipClosures      map[*Func][]*OwnershipClosure
	OwnershipBorrowEntries map[*Func]*OwnershipClosure
	OwnershipBorrowDrops   map[*Func]map[*Name]*Name

	// OwnershipAppends associates checked self-appends with their backing allocation records.
	OwnershipAppends map[*CallExpr]*Name

	// OwnershipMaps lists the nonescaping local maps lowered after ordering.
	OwnershipMaps map[*Func][]*Name

	// OwnershipReadOnly records checked, call-duration borrows by formal index.
	// Each bit belongs to a concrete function, independent of its signature type.
	OwnershipReadOnly map[*Func][]byte

	// OwnershipResultParam maps private pointer-returning functions to the
	// argument they return unchanged. These functions cannot be exported.
	OwnershipResultParam map[*Func]int

	// Imports, listed in source order.
	// See golang.org/issue/31636.
	Imports []*types.Pkg

	// Init functions, listed in source order.
	Inits []*Func

	// Funcs contains all (instantiated) functions, methods, and
	// function literals to be compiled.
	Funcs []*Func

	// Externs holds constants, (non-generic) types, and variables
	// declared at package scope.
	Externs []*Name

	// AsmHdrDecls holds declared constants and struct types that should
	// be included in -asmhdr output. It's only populated when -asmhdr
	// is set.
	AsmHdrDecls []*Name

	// Cgo directives.
	CgoPragmas [][]string

	// Variables with //go:embed lines.
	Embeds []*Name

	// PluginExports holds exported functions and variables that are
	// accessible through the package plugin API. It's only populated
	// for -buildmode=plugin (i.e., compiling package main and -dynlink
	// is set).
	PluginExports []*Name
}

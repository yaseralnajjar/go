// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"strings"
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An archive may request specialization of a method. Even after a
// successful read there must be no permission to call the original.
func TestSyncMethodDirectory(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("sync.directory", "state")
	word := types.Types[types.TINT]
	ch := types.NewChan(word, types.Cboth)
	record := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("State")))
	record.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("Ready"), ch)}))
	sig := types.NewSignature(types.NewField(pos, nil, types.NewPtr(record)), []*types.Field{types.NewField(pos, nil, word)}, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("(*State).Send"), sig)
	method := types.NewField(pos, pkg.Lookup("Send"), sig)
	method.Nname = fn.Nname
	methods := []*types.Field{method}
	typecheck.Target = ir.NewPackage(true)
	markTemplate(typecheck.Target, fn)
	var w bytes.Buffer
	WriteMethodSummaries(&w, methods)
	data := w.String()
	if !strings.HasSuffix(data, "\x02") {
		t.Fatalf("missing arity including receiver in %x", data)
	}
	for _, bad := range []string{data[:len(data)-1], data[:len(data)-1] + "\x01", data[:len(data)-1] + "\x03", data + "\x00", strings.Replace(data, "Send", "Recv", 1)} {
		typecheck.Target = ir.NewPackage(true)
		if err := ReadMethodSummaries(strings.NewReader(bad), methods); err == nil || len(typecheck.Target.OwnershipTemplates) != 0 || len(typecheck.Target.OwnershipSummaries) != 0 {
			t.Fatalf("invalid directory %x published or accepted: %v", bad, err)
		}
	}
	typecheck.Target = ir.NewPackage(true)
	if err := ReadMethodSummaries(strings.NewReader(data), methods); err != nil || !SyncMethodTemplate(typecheck.Target, fn) || len(typecheck.Target.OwnershipSummaries) != 0 {
		t.Fatalf("want a request for a body and no call summary: %v", err)
	}
}

// Move a plain store across a launch and inject effects into a seemingly
// harmless store. The independent post-lowering audit must notice both.
func TestReceiverInitializationAudit(t *testing.T) {
	initReleaseTestTypes()
	path, local, target := base.Ctxt.Pkgpath, types.LocalPkg, typecheck.Target
	defer func() { base.Ctxt.Pkgpath, types.LocalPkg, typecheck.Target = path, local, target }()
	pos := src.NoXPos
	pkg := types.NewPkg("sync.entry", "main")
	base.Ctxt.Pkgpath, types.LocalPkg, typecheck.Target = "main", pkg, ir.NewPackage(true)
	sig := types.NewSignature(nil, nil, nil)
	main := ir.NewFunc(pos, pos, pkg.Lookup("main"), sig)
	typecheck.Target.Funcs = []*ir.Func{main}
	start := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawn"), sig)
	x := ir.NewNameAt(pos, pkg.Lookup("count"), types.Types[types.TINT])
	x.Class = ir.PEXTERN
	lock := ir.NewNameAt(pos, pkg.Lookup("guard"), types.Types[types.TUINT32])
	guards := map[*ir.Name][]ir.OwnershipGuard{x: {whole(x).guard(lock)}}
	store := ir.NewAssignStmt(pos, x, ir.NewInt(pos, 3))
	spawn := ir.NewCallExpr(pos, ir.OCALLFUNC, start.Nname, nil)
	hidden := ir.NewAssignStmt(pos, x, ir.NewInt(pos, 4))
	hidden.SetInit(ir.Nodes{spawn})
	for _, tc := range []struct {
		name  string
		body  ir.Nodes
		valid bool
	}{
		{"initial", ir.Nodes{store, spawn}, true},
		{"late", ir.Nodes{spawn, store}, false},
		{"hidden", ir.Nodes{hidden}, false},
		{"read", ir.Nodes{ir.NewAssignStmt(pos, x, x)}, false},
		{"recursive", ir.Nodes{store, ir.NewCallExpr(pos, ir.OCALLFUNC, main.Nname, nil)}, false},
	} {
		main.Body = tc.body
		if got := verifyMutexes(main, guards, nil); got != tc.valid {
			t.Errorf("%s: audit = %v, want %v", tc.name, got, tc.valid)
		}
	}
}

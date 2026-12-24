// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/internal/objfile"
	"go/ast"
	"go/parser"
	"go/token"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Use the unmodified syscall generator output as an independent
// check on which operations may enter the kernel with a processor.
// Cover every ownership wrapper, even on a different host.
func checkDescriptorScheduling(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "src", "syscall", "zsyscall_linux_amd64.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := make(map[string]bool)
	queries := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		for n := range ast.Preorder(fn.Body) {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok {
				continue
			}
			name := strings.ToLower(fn.Name.Name)
			switch id.Name {
			case "RawSyscall", "RawSyscall6":
				raw[name] = true
			case "rawSyscallNoError":
				if fn.Type.Params.NumFields() == 0 {
					queries[name] = true
				}
			}
		}
	}
	for _, fd := range objabi.OwnershipFDs {
		name := strings.ToLower(fd.Op)
		if fd.Name == "Getrlimit" || fd.Name == "setrlimit" {
			name = "prlimit1"
		}
		if (fd.Result == objabi.FDRawInt) != queries[name] {
			t.Errorf("%s: raw query contract differs from syscall", fd.Name)
		}
		if fd.Result == objabi.FDRawInt {
			continue
		}
		got := ownershipFileStart(fd.Op) == "runtime.ownershipImmediateFile"
		if want := raw[name]; got != want {
			t.Errorf("%s: immediate=%t, upstream RawSyscall=%t", fd.Op, got, want)
		}
	}
}

// Assemble for the target even when testing on a different host. Every
// permitted entry must have a unique implementation. Changing any bit,
// truncating the leaf or substituting another operation must fail.
func TestOwnershipDescriptorABI(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	root := testenv.GOROOT(t)
	checkDescriptorScheduling(t, root)
	leaves := make(map[string][]byte)
	for _, file := range []string{"ownership_file_linux_amd64.s", "ownership_socket_linux_amd64.s", "ownership_transfer_linux_amd64.s", "ownership_system_linux_amd64.s"} {
		path := filepath.Join(t.TempDir(), "descriptor.o")
		cmd := testenv.Command(t, testenv.GoToolPath(t), "tool", "asm", "-p", "runtime", "-I", filepath.Join(root, "pkg", "include"), "-o", path, filepath.Join(root, "src", "runtime", file))
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "GOAMD64=v1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("assemble %s: %v\n%s", file, err, out)
		}
		f, err := objfile.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		base, data, err := f.Text()
		if err != nil {
			t.Fatal(err)
		}
		syms, err := f.Symbols()
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range syms {
			if s.Code != 'T' {
				continue
			}
			op, ok := strings.CutPrefix(s.Name, "runtime.ownershipSys")
			if !ok || s.Size <= 0 || leaves[op] != nil {
				t.Fatalf("unexpected assembly entry %s", s.Name)
			}
			start := s.Addr - base
			leaves[op] = data[start : start+uint64(s.Size)]
		}
	}
	// Scheduler waits and their wakeup operations have no application wrappers.
	ops := []string{"Ppoll", "PollPID", "PollInterrupt", "BlockPoll", "NotifyPoll", "WaitPoll"}
	for i := range objabi.OwnershipFDs {
		fd := &objabi.OwnershipFDs[i]
		ops = append(ops, fd.Op)
		if ownershipFileEntry("runtime."+fd.Runtime()) != fd {
			t.Errorf("entry does not identify %s", fd.Name)
		}
		// A caller cannot substitute the raw leaf for a Go wrapper
		// or route a direct query through an unchecked wrapper.
		other := "runtime.ownershipSys" + fd.Op
		if fd.Result == objabi.FDRawInt {
			other = "runtime.ownership" + fd.Op + "FD"
		}
		if ownershipFileEntry(other) != nil {
			t.Errorf("unexpected alternate entry for %s: %s", fd.Name, other)
		}
	}
	for _, op := range ops {
		code := leaves[op]
		if !ownershipFileLeafAMD64(op, code) {
			t.Fatalf("missing or invalid %s entry %x", op, code)
		}
		for other, body := range leaves {
			if other != op && (ownershipFileLeafAMD64(op, body) || ownershipFileLeafAMD64(other, code)) {
				t.Errorf("%s and %s are interchangeable", op, other)
			}
		}
		for i := range code {
			if ownershipFileLeafAMD64(op, code[:i]) {
				t.Errorf("accepted %s truncated at byte %d", op, i)
			}
			for bit := byte(1); bit != 0; bit <<= 1 {
				code[i] ^= bit
				if ownershipFileLeafAMD64(op, code) {
					t.Errorf("accepted altered %s entry %x", op, code)
				}
				code[i] ^= bit
			}
		}
		delete(leaves, op)
	}
	for op := range leaves {
		t.Errorf("undeclared descriptor operation %s", op)
	}
}

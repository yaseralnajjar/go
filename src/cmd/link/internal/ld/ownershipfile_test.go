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
		if fd.Package() == "internal/poll" {
			// The assembly audit checks the unconditional MSG_DONTWAIT
			// flag, which the general syscall wrappers do not require.
			if !got || fd.Op != "Recv" && fd.Op != "Send" {
				t.Errorf("unexpected poll transfer %s (immediate=%t)", fd.Op, got)
			}
			continue
		}
		if want := raw[name]; got != want {
			t.Errorf("%s: immediate=%t, upstream RawSyscall=%t", fd.Op, got, want)
		}
	}
}

// Assemble the release's target code even when testing the linker on
// another host. The returned slices belong to the test and can be altered.
func ownershipAssemblyLeaves(t *testing.T, pkg, file, level string) map[string][]byte {
	t.Helper()
	root := testenv.GOROOT(t)
	leaves := make(map[string][]byte)
	path := filepath.Join(t.TempDir(), "leaf.o")
	cmd := testenv.Command(t, testenv.GoToolPath(t), "tool", "asm", "-p", pkg, "-D", "GOAMD64_"+level, "-I", filepath.Join(root, "pkg", "include"), "-o", path, filepath.Join(root, "src", pkg, file))
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "GOAMD64="+level)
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
		if s.Size <= 0 || leaves[s.Name] != nil {
			t.Fatalf("invalid assembly entry %s", s.Name)
		}
		start := s.Addr - base
		leaves[s.Name] = data[start : start+uint64(s.Size)]
	}
	return leaves
}

func TestOwnershipCPULeaves(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	for i, level := range []string{"v1", "v2", "v3", "v4"} {
		leaves := ownershipAssemblyLeaves(t, "internal/cpu", "cpu_x86.s", level)
		for _, name := range []string{"internal/cpu.cpuid", "internal/cpu.xgetbv", "internal/cpu.getGOAMD64level"} {
			code := leaves[name]
			checkOwnershipLeaf(t, name, code, func(op string, b []byte) bool { return ownershipCPULeaf(op, b, i+1) })
			if name == "internal/cpu.getGOAMD64level" && ownershipCPULeaf(name, code, (i+1)%4+1) {
				t.Errorf("accepted %s at wrong level", name)
			}
			delete(leaves, name)
		}
		if len(leaves) != 0 {
			t.Errorf("unexpected CPU leaves %v", leaves)
		}
	}
}

func TestOwnershipDescriptorABI(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	root := testenv.GOROOT(t)
	checkDescriptorScheduling(t, root)
	leaves := make(map[string][]byte)
	for _, file := range []string{"ownership_file_linux_amd64.s", "ownership_socket_linux_amd64.s", "ownership_transfer_linux_amd64.s", "ownership_system_linux_amd64.s"} {
		for name, data := range ownershipAssemblyLeaves(t, "runtime", file, "v1") {
			op, ok := strings.CutPrefix(name, "runtime.ownershipSys")
			if !ok || leaves[op] != nil {
				t.Fatalf("unexpected assembly entry %s", name)
			}
			leaves[op] = data
		}
	}
	// Scheduler waits and their wakeup operations have no application wrappers.
	ops := []string{"Ppoll", "PollPID", "PollInterrupt", "BlockPoll", "NotifyPoll", "WaitPoll", "RaisePipe"}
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
		checkOwnershipLeaf(t, op, code, ownershipFileLeafAMD64)
		for other, body := range leaves {
			if other != op && (ownershipFileLeafAMD64(op, body) || ownershipFileLeafAMD64(other, code)) {
				t.Errorf("%s and %s are interchangeable", op, other)
			}
		}
		delete(leaves, op)
	}
	for op := range leaves {
		t.Errorf("undeclared descriptor operation %s", op)
	}
}

func checkOwnershipLeaf(t *testing.T, op string, code []byte, accepts func(string, []byte) bool) {
	t.Helper()
	if !accepts(op, code) {
		t.Fatalf("missing or invalid %s entry %x", op, code)
	}
	for i := range code {
		if accepts(op, code[:i]) {
			t.Errorf("accepted %s truncated at byte %d", op, i)
		}
		for bit := byte(1); bit != 0; bit <<= 1 {
			code[i] ^= bit
			if accepts(op, code) {
				t.Errorf("accepted altered %s entry %x", op, code)
			}
			code[i] ^= bit
		}
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import (
	"cmd/internal/objabi"
	"cmd/internal/objfile"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Assemble for the target even when testing on a different host. Every
// permitted entry must have a unique implementation. Changing any bit,
// truncating the leaf or substituting another operation must fail.
func TestOwnershipDescriptorABI(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	root := testenv.GOROOT(t)
	leaves := make(map[string][]byte)
	for _, file := range []string{"ownership_file_linux_amd64.s", "ownership_socket_linux_amd64.s", "ownership_transfer_linux_amd64.s"} {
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
	for _, fd := range objabi.OwnershipFDs {
		op := fd.Op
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

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"encoding/json"
	"internal/testenv"
	"slices"
	"strings"
	"testing"
)

func TestRuntimeInventory(t *testing.T) {
	testenv.MustHaveGoBuild(t)
	cmd := testenv.Command(t, testenv.GoToolPath(t), "list", "-export", "-f", "{{.Export}}", "runtime")
	cmd.Env = append(cmd.Environ(), "GOOS=linux", "GOARCH=amd64", "GOAMD64=v1", "CGO_ENABLED=0", "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(string(out))
	names := []string{"runtime.makechan", "runtime.runqget", "runtime.park_m", "gogo", "runtime.systemstack"}
	var b bytes.Buffer
	if err := run(path, names, &b); err != nil {
		t.Fatal(err)
	}
	var functions []function
	if err := json.Unmarshal(b.Bytes(), &functions); err != nil {
		t.Fatal(err)
	}
	// The register jump in the assembly body has no R_CALLIND marker.
	// park_m has a marked indirect Go call. The stock channel allocator
	// has a real text relocation to mallocgc, with an instruction operand.
	have := make(map[string]bool)
	for _, f := range functions {
		switch f.Name {
		case "runtime.makechan":
			have[f.Name] = slices.ContainsFunc(f.Relocations, func(r reloc) bool {
				return r.Target == "runtime.mallocgc" && r.Type == "R_CALL" && r.Size != 0 && r.Instruction != nil && strings.HasPrefix(r.Instruction.Instruction, "CALL ")
			})
		case "runtime.park_m":
			have[f.Name] = len(f.Indirect) > 0 && slices.ContainsFunc(f.Relocations, func(r reloc) bool { return r.Type == "R_CALLIND" })
		case "gogo":
			have[f.Name] = len(f.Indirect) == 1 && strings.HasPrefix(f.Indirect[0].Instruction, "JMP ") &&
				!slices.ContainsFunc(f.Relocations, func(r reloc) bool { return r.Type == "R_CALLIND" })
		case "runtime.runqget":
			have[f.Name] = len(f.Indirect) == 0 && f.NoSplit && f.TextSHA256 != ""
		case "runtime.systemstack":
			have[f.Name] = have[f.Name] || slices.ContainsFunc(f.Indirect, func(v transfer) bool { return strings.HasPrefix(v.Instruction, "JMP ") })
		}
	}
	for _, name := range names {
		if !have[name] {
			t.Errorf("missing expected code or relocation evidence for %s", name)
		}
	}
	if err := run(path, []string{"runtime.nonexistentSchedulerEntry"}, &b); err == nil {
		t.Fatal("missing text symbol was accepted")
	}
}

// A REX prefix can precede a zero-width call marker, and a tail jump through
// memory need not have any relocation. Both transfers must still be recorded.
func TestInstructionEvidence(t *testing.T) {
	fn := function{Relocations: []reloc{{Offset: 1, Type: "R_CALLIND"}}}
	if err := fn.decode([]byte{0x41, 0xff, 0xd4, 0xff, 0x23, 0xc3}); err != nil {
		t.Fatal(err)
	}
	if len(fn.Indirect) != 2 || fn.Indirect[0].Offset != 0 || fn.Indirect[1].Offset != 3 ||
		fn.Relocations[0].Instruction == nil || fn.Relocations[0].Instruction.Offset != 0 {
		t.Fatalf("%+v", fn)
	}
	code := []byte{0xe8, 0, 0, 0, 0, 0xc3}
	for _, r := range []reloc{
		{Offset: 0, Size: 4, Type: "R_CALL"},
		{Offset: 2, Size: 4, Type: "R_CALL"},
		{Offset: 1, Type: "R_CALLIND"},
		{Offset: 6, Size: 4, Type: "R_PCREL"},
		{Offset: 0, Type: "RelocType(10000)"},
	} {
		bad := function{Relocations: []reloc{r}}
		if err := bad.decode(code); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

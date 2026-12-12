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
				return r.Target == "runtime.mallocgc" && r.Type == "R_CALL" && r.Size != 0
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

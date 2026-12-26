// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnershipCompilerInputs(t *testing.T) {
	dir := setup(t)
	write(t, dir, "p.go", "package p\nfunc First() {}\nfunc Last() {}\n")
	write(t, dir, "coverage.json", "{}")
	tool := testenv.GoToolPath(t)
	for _, tt := range []struct {
		name  string
		arch  string
		flags []string
		want  string
	}{
		{"incomplete", "amd64", nil, "requires complete Go sources (-complete)"},
		{"target", "arm64", []string{"-complete"}, "requires linux/amd64, got linux/arm64"},
		{"bounds", "amd64", []string{"-complete", "-B"}, "bounds checks must be enabled (remove -B)"},
		{"instrumentation", "amd64", []string{"-complete", "-race"}, "cannot instrument checked code"},
		{"coverage", "amd64", []string{"-complete", "-coveragecfg=coverage.json"}, "coverage instrumentation (-coveragecfg) is unsupported"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"tool", "compile", "-p", "p", "-ownership"}, tt.flags...)
			cmd := testenv.Command(t, tool, append(args, "p.go")...)
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "GOARCH="+tt.arch, "GOAMD64=v1", "GOFLAGS=", "GOWORK=off")
			out, err := cmd.CombinedOutput()
			// The failure is independent of the last declaration in p.go.
			if err == nil || !strings.HasPrefix(string(out), "ownership: "+tt.want) || strings.Contains(string(out), "p.go:") {
				t.Fatalf("compile %v: %v\n%s", tt.flags, err, out)
			}
		})
	}
}

func TestOwnershipEmbedDiagnostics(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	// Use the export data for embed directly. Building the entire dependency
	// graph in checked mode could fail before reaching the declarations.
	imports := must(tool, "list", "-export", "-f", "packagefile embed={{.Export}}", "embed")
	write(t, dir, "imports", imports)
	write(t, dir, "data", "contents")
	write(t, dir, "embedcfg", fmt.Sprintf(`{"Patterns":{"data":["data"]},"Files":{"data":%q}}`, filepath.Join(dir, "data")))
	write(t, dir, "p.go", `package p
import _ "embed"
//go:embed data
var text string
//go:embed data
var buf []byte
func Last() {}
`)
	args := []string{"tool", "compile", "-p", "p", "-complete", "-importcfg", "imports", "-embedcfg", "embedcfg"}
	must(tool, append(args, "p.go")...)
	out, err := run(tool, append(args, "-ownership", "p.go")...)
	if err == nil || !strings.Contains(out, "p.go:4:5: ownership: //go:embed is unsupported for variable text") ||
		!strings.Contains(out, "p.go:6:5: ownership: //go:embed is unsupported for variable buf") {
		t.Fatalf("expected both embedded declarations: %v\n%s", err, out)
	}
}

func TestOwnershipLinknameDiagnostics(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	tool := testenv.GoToolPath(t)
	args := []string{"tool", "compile", "-p", "leaf", "-complete"}
	const header = "package leaf\nimport _ \"unsafe\"\n"
	for _, tt := range []struct {
		name, declarations string
		want               []string
	}{
		{"blank", "", []string{`ownership: import of "unsafe" is unsupported`}},
		{"function", `//go:linkname next ext.Next
func next() int
`, []string{"leaf.go:4:6: ownership: cannot verify function next linked to ext.Next by //go:linkname"}},
		{"both", `//go:linkname counter ext.Counter
var counter int
//go:linkname next ext.Next
func next() int
func Read() int { return counter + next() }
`, []string{
			"leaf.go:4:5: ownership: cannot verify package variable counter linked to ext.Counter by //go:linkname",
			"leaf.go:6:6: ownership: cannot verify function next linked to ext.Next by //go:linkname",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			write(t, dir, "leaf.go", header+tt.declarations)
			must(tool, append(args, "leaf.go")...)
			out, err := run(tool, append(args, "-ownership", "leaf.go")...)
			if err == nil || strings.Count(out, "ownership:") != len(tt.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("compile: %v\n%s", err, out)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in %s", want, out)
				}
			}
		})
	}
}

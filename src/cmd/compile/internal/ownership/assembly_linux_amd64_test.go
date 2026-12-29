// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnershipAssembly(t *testing.T) {
	dir := setup(t)
	tool := testenv.GoToolPath(t)
	_, must := archiveCommands(t, dir)
	const probe = "crypto/ownershipprobe"
	const sig = "crypto/internal/boring/sig"
	main := filepath.Join(testenv.GOROOT(t), "src", probe, "main.go")
	data, err := json.Marshal(map[string]map[string]string{"Replace": {main: filepath.Join(dir, "main.go")}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "overlay.json", string(data))
	overlay := "-overlay=" + filepath.Join(dir, "overlay.json")
	write(t, dir, "main.go", `package main
import ("crypto/internal/boring/sig"; "internal/runtime/sys")
func main(){sig.StandardCrypto();println(sys.DITSupported,sys.DITEnabled())}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append(flags, overlay, probe)...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if got := must(filepath.Join(dir, "app")); got != "false false\n" {
			t.Fatalf("run %v: %q", flags, got)
		}
		syms := must(tool, "tool", "nm", "app")
		if !strings.Contains(syms, sig+".StandardCrypto.abi0") || strings.Contains(syms, sig+".FIPSOnly.abi0") {
			t.Fatalf("wrong live assembly entries with %v", flags)
		}
	}
	for _, name := range []string{"GetCallerPC", "GetCallerSP", "GetClosurePtr"} {
		write(t, dir, "main.go", "package main\nimport \"internal/runtime/sys\"\nfunc main(){if false { _ = sys."+name+" }}\n")
		if out, err := build(t, dir, "-ownership", overlay, probe); err == nil || !strings.Contains(out, "cannot expose runtime frame intrinsic "+name) {
			t.Fatalf("frame access %s: %v\n%s", name, err, out)
		}
	}
	// Modify an unused entry. The build must inspect the whole object,
	// including metadata, before the linker can eliminate anything.
	for _, tc := range []struct{ name, file, old, new, want string }{
		{"arguments", "sig.go", "func FIPSOnly()", "func FIPSOnly(x int)", "unsupported assembly declaration"},
		{"missing", "sig.go", "func FIPSOnly()", "func FIPSOnly() {}", "assembly definitions must match"},
		{"data", "sig_amd64.s", "#include \"textflag.h\"", "#include \"textflag.h\"\nGLOBL ·unused(SB),NOPTR,$8", "assembly definitions must match"},
		{"instruction", "sig_amd64.s", "TEXT ·FIPSOnly(SB),NOSPLIT,$0", "TEXT ·FIPSOnly(SB),NOSPLIT,$0\n BYTE $0x90", "cannot verify assembly"},
		{"jump", "sig_amd64.s", "BYTE $0x1D; BYTE $0xF4", "BYTE $0x1C; BYTE $0xF4", "cannot verify assembly"},
		{"arguments metadata", "sig_amd64.s", "TEXT ·FIPSOnly(SB),NOSPLIT,$0", "TEXT ·FIPSOnly(SB),NOSPLIT,$0-8", "cannot verify assembly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := packageSourceOverlay(t, sig, tc.file, [2]string{tc.old, tc.new})
			if out, err := build(t, dir, "-ownership", edit, sig); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("build %v\n%s", err, out)
			}
		})
	}
}

func TestOwnershipAssemblyLink(t *testing.T) {
	dir := setup(t)
	tool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	cfg := must(tool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg+"packagefile leaf=leaf.a\n")
	write(t, dir, "leaf.go", "package leaf\nfunc Marker()\n")
	write(t, dir, "main.go", "package main\nimport \"leaf\"\nfunc main(){leaf.Marker();println(7)}\n")
	write(t, dir, "symabis", "def leaf.Marker ABI0\n")
	compile := []string{"tool", "compile", "-ownership", "-std", "-p", "leaf", "-symabis", "symabis", "-pack", "-o", "leaf.a", "leaf.go"}
	must(tool, compile...)
	must(tool, "tool", "compile", "-ownership", "-complete", "-p", "main", "-importcfg", "cfg", "-pack", "-o", "main.a", "main.go")
	link := []string{"tool", "link", "-linkmode=internal", "-importcfg", "cfg", "-o", "app", "main.a"}
	if out, err := run(tool, link...); err == nil || !strings.Contains(out, "incomplete assembly definitions") {
		t.Fatalf("missing assembly: %v\n%s", err, out)
	}
	pack := func(body string) {
		t.Helper()
		write(t, dir, "leaf.s", "#include \"textflag.h\"\nTEXT ·Marker(SB),NOSPLIT,$0-0\n"+body+"\n")
		must(tool, "tool", "asm", "-std", "-I", filepath.Join(testenv.GOROOT(t), "pkg", "include"), "-p", "leaf", "-o", "leaf.o", "leaf.s")
		must(tool, "tool", "pack", "r", "leaf.a", "leaf.o")
	}
	pack("RET")
	must(tool, link...)
	if got := must(filepath.Join(dir, "app")); got != "7\n" {
		t.Fatalf("control: %q", got)
	}
	must(tool, compile...)
	pack("BYTE $0x90\nRET")
	if out, err := run(tool, link...); err == nil || !strings.Contains(out, "cannot verify assembly function") {
		t.Fatalf("changed assembly: %v\n%s", err, out)
	}
}

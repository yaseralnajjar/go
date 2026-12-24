// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"cmd/internal/goobj"
	"cmd/internal/objabi"
	"encoding/binary"
	"internal/testenv"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The wire version is a single byte, even for versions above 127.
var summaryPrefix = "GoOB" + string([]byte{objabi.OwnershipVersion})

// Independently pin the boundary between fixed result tags and
// parameter ordinals for both valid and malformed archive tests.
const (
	wireElementResult       = 29
	wireBoundedStringResult = 30
	wireTextErrorResult     = 31
	wireFirstFormal         = wireTextErrorResult + 1
)

func TestOwnershipLinkHeader(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "main.go", "package main\nfunc main(){println(\"ok\")}")
	// Check split output too: public export data remains readable, while
	// the linker member requires both halves of the mode marker.
	must(goTool, "tool", "compile", "-p", "main", "-complete", "-ownership", "-linkobj", "machine.a", "-o", "exports.a", "main.go")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	machine, exports := read("machine.a"), read("exports.a")
	header := []byte(objabi.OwnershipLinkHeader())
	if !bytes.Contains(exports, []byte(objabi.HeaderString())) || bytes.Contains(exports, header) || bytes.Count(machine, header) != 1 {
		t.Fatal("expected ownership header only on the machine-code member")
	}
	magic := bytes.Index(machine, []byte(goobj.Magic))
	if magic < 0 {
		t.Fatal("missing machine-code header")
	}
	i := magic + len(goobj.Magic) + len(goobj.Header{}.Fingerprint)
	flags := binary.LittleEndian.Uint32(machine[i:])
	if flags&(goobj.ObjFlagOwnership|goobj.ObjFlagUnlinkable) != goobj.ObjFlagOwnership|goobj.ObjFlagUnlinkable {
		t.Fatalf("missing checked-link guard in flags %#x", flags)
	}
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg)
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "machine.a"}
	must(goTool, link...)
	if got := must(filepath.Join(dir, "app")); got != "ok\n" {
		t.Fatalf("checked executable: %q", got)
	}
	// An old checked importer can read the ordinary export header but
	// interprets every imported pointer result as a fresh allocation.
	oldHeader := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v1\n")
	// Change the toolchain version without resizing the archive member.
	version := bytes.Fields(oldHeader)[4]
	priorToolchain := bytes.Replace(oldHeader, version, bytes.Repeat([]byte("x"), len(version)), 1)
	// The previous worker ABI has no channel index or argument count.
	singleChannel := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v6\n")
	// The fixed-stack runtime has no linker-provided reservation table.
	fixedStack := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v7\n")
	// Version 8 does not certify non-retaining string parameters.
	staticStrings := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v8\n")
	oldSpawn := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v9\n")
	staticStack := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v10\n")
	oldStrings := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v11\n")
	borrowedKeys := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v12\n")
	singleProbe := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v13\n")
	// Version 142 cannot describe which keys a helper can retain.
	oldMapEffects := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v142\n")
	// Version 158 predates the per-variable package read markers.
	oldGlobals := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v158\n")
	// Version 159 interprets fresh slice tags as parameter ordinals.
	oldSlices := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v159\n")
	// Version 160 cannot convey a fresh leading result beside an error.
	oldTuples := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v160\n")
	// Version 161 cannot distinguish receiver and argument capacities.
	oldReceivers := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v161\n")
	// Version 205 encodes a result position above three length flags.
	oldLengths := []byte(strings.TrimSuffix(objabi.HeaderString(), "\n") + " ownership-v205\n")
	for _, stale := range [][]byte{oldLengths, oldReceivers, oldTuples, oldSlices, oldGlobals, oldMapEffects, oldHeader, singleChannel, fixedStack, staticStrings, oldSpawn, staticStack, oldStrings, borrowedKeys, singleProbe, priorToolchain} {
		write(t, dir, "stale.a", string(bytes.Replace(machine, header, stale, 1)))
		for _, flags := range [][]string{nil, {"-f"}} {
			args := append([]string{"tool", "link", "-importcfg", "cfg", "-o", "stale"}, flags...)
			if out, err := run(goTool, append(args, "stale.a")...); err == nil || !strings.Contains(out, "incompatible ownership object version") {
				t.Fatalf("linked stale ownership ABI %v: %v\n%s", flags, err, out)
			}
		}
	}
	// Release CI supplies the stock linker of this exact Go version. An
	// ordinary control must link against the identical runtime archive.
	if stock := os.Getenv("GO_TEST_OWNERSHIP_STOCK_LINK"); stock != "" {
		must(goTool, "tool", "compile", "-complete", "-p", "main", "-o", "ordinary.a", "main.go")
		must(stock, "-importcfg", "cfg", "-o", "ordinary", "ordinary.a")
		if got := must(filepath.Join(dir, "ordinary")); got != "ok\n" {
			t.Fatalf("ordinary control: %q", got)
		}
		for _, entry := range []bool{false, true} {
			args := []string{"-importcfg", "cfg", "-o", "stock"}
			if entry {
				args = append(args, "-E", "_rt0_amd64_linux_ownership")
			}
			for _, force := range []bool{false, true} {
				link := slices.Clone(args)
				want := "linked object header mismatch"
				if force {
					link = append(link, "-f")
					want = "unlinkable object"
				}
				out, err := run(stock, append(link, "machine.a")...)
				if err == nil || !strings.Contains(out, want) {
					t.Fatalf("stock linker %v: %v %s", link, err, out)
				}
				if info, err := os.Stat(filepath.Join(dir, "stock")); err != nil && !os.IsNotExist(err) || err == nil && info.Size() != 0 {
					t.Fatalf("stock linker output: %v %v", info, err)
				}
			}
		}
	}
	// The checked-link exception must not make a package compiled
	// without a package path linkable.
	write(t, dir, "leaf.go", "package leaf\nfunc Value() int { return 1 }")
	must(goTool, "tool", "compile", "-complete", "-ownership", "-o", "leaf.a", "leaf.go")
	if out, err := run(goTool, "tool", "link", "-f", "-importcfg", "cfg", "-o", "missingpath", "leaf.a"); err == nil || !strings.Contains(out, "unlinkable object") {
		t.Fatalf("missing package path: %v %s", err, out)
	}
	for _, tc := range []struct {
		name, diagnostic string
		clear            uint32
	}{
		{"without_mode", "inconsistent ownership object header", goobj.ObjFlagOwnership},
		{"without_guard", "inconsistent ownership object header", goobj.ObjFlagUnlinkable},
		{"unknown_variant", "incompatible ownership object version", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := bytes.Clone(machine)
			binary.LittleEndian.PutUint32(b[i:], flags&^tc.clear)
			if tc.clear == 0 {
				j := bytes.Index(b, header)
				b[j+len(header)-2] = 'x' // invalid for every numeric version
			}
			if err := os.WriteFile(filepath.Join(dir, "machine.a"), b, 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := run(goTool, append([]string{"tool", "link", "-f"}, link[2:]...)...); err == nil || !strings.Contains(out, tc.diagnostic) {
				t.Fatalf("forced link: %v %s", err, out)
			}
		})
	}
}

// A variable can appear in several checked functions. Losing a single
// read marker in main must withdraw permission from a worker, even if
// that worker and the other variable still have valid markers.
func TestPublishedObject(t *testing.T) {
	machine, relink := publishedArchive(t, `package main
var Left=20
var Right=22
func worker(out chan int){out<-Left+Right}
func main(){out:=make(chan int);go worker(out);n:=<-out;if n==Left+Right{println(n)}}`)
	start := bytes.Index(machine, []byte(goobj.Magic))
	for _, name := range []string{"main.main", "main.worker"} {
		for _, malformed := range []bool{false, true} {
			data := bytes.Clone(machine)
			r := goobj.NewReaderFromBytes(data[start:], false)
			found := 0
			for i := range uint32(r.NSym()) {
				if r.Sym(i).Name(r) != name {
					continue
				}
				for j := range r.NReloc(i) {
					m := r.Reloc(i, j)
					if m.Type() != uint16(objabi.R_OWNERSHIPREAD) {
						continue
					}
					found++
					if found == 1 {
						if malformed {
							m.SetAdd(1)
						} else {
							m.SetType(uint16(objabi.R_USEFIELD))
						}
					}
				}
			}
			if found != 2 {
				t.Fatalf("got %d read markers for %s", found, name)
			}
			want := "worker reaches package state"
			if malformed {
				want = "invalid package read"
			}
			relink(data, want)
		}
	}
}

func publishedArchive(t *testing.T, source string) ([]byte, func([]byte, string)) {
	t.Helper()
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "main.go", source)
	must(goTool, "tool", "compile", "-p", "main", "-complete", "-ownership", "-linkobj", "machine.a", "-o", "exports.a", "main.go")
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg)
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "machine.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "42\n" {
		t.Fatalf("control: %q", out)
	}
	machine, err := os.ReadFile(filepath.Join(dir, "machine.a"))
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(machine, []byte(goobj.Magic))
	if start < 0 {
		t.Fatal("missing object header")
	}
	return machine, func(data []byte, want string) {
		t.Helper()
		write(t, dir, "machine.a", string(data))
		if out, err := run(goTool, link...); err == nil || !strings.Contains(out, want) {
			t.Fatalf("want %q: %v %s", want, err, out)
		}
	}
}

// An ownership read of an immutable pointer also certifies the complete
// backing object. Check that the linker validates that second hop even
// in a process without workers.
func TestStaticRecordObject(t *testing.T) {
	machine, relink := publishedArchive(t, `package main
type Config struct{N int}
var Left=&Config{20}
var Right=&Config{22}
func main(){println(Left.N+Right.N)}`)
	start := bytes.Index(machine, []byte(goobj.Magic))
	for _, tc := range []struct{ name, want string }{
		{"interior", "invalid package read"},
		{"wrong size", "invalid package read"},
		{"shared storage", "unverified reference to static record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Clone(machine)
			r := goobj.NewReaderFromBytes(data[start:], false)
			var left, right, read *goobj.Reloc
			for i := range uint32(r.NSym()) {
				for j := range r.NReloc(i) {
					m := r.Reloc(i, j)
					switch r.Sym(i).Name(r) {
					case "main.Left":
						left = m
					case "main.Right":
						right = m
					case "main.main":
						if m.Type() == uint16(objabi.R_OWNERSHIPREAD) {
							read = m
						}
					}
				}
			}
			if left == nil || right == nil || read == nil || read.Add() != 8 || left.Type() != uint16(objabi.R_ADDR) || right.Type() != uint16(objabi.R_ADDR) {
				t.Fatal("missing static pointer or read marker")
			}
			switch tc.name {
			case "interior":
				left.SetAdd(1)
			case "wrong size":
				read.SetAdd(4)
			case "shared storage":
				right.SetSym(left.Sym())
			}
			relink(data, tc.want)
		})
	}
}

// The channel count alone cannot distinguish a worker without a handle
// from an ordinary function. The linker needs a positive entry proof.
func TestValueWorkerObject(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "main.go", `package main
func worker(k int){if k!=1{println("bad")}}
func main(){go worker(1)}`)
	must(goTool, "tool", "compile", "-p", "main", "-complete", "-ownership", "-linkobj", "machine.a", "-o", "exports.a", "main.go")
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "cfg", cfg)
	link := []string{"tool", "link", "-importcfg", "cfg", "-o", "app", "machine.a"}
	must(goTool, link...)
	data, err := os.ReadFile(filepath.Join(dir, "machine.a"))
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(data, []byte(goobj.Magic))
	if start < 0 {
		t.Fatal("missing object header")
	}
	r := goobj.NewReaderFromBytes(data[start:], false)
	var info []byte
	for i := range uint32(r.NSym()) {
		if r.Sym(i).Name(r) != "main.worker" {
			continue
		}
		for j := range r.NAux(i) {
			a := r.Aux(i, j)
			if a.Type() != goobj.AuxFuncInfo {
				continue
			}
			ref := a.Sym()
			if ref.PkgIdx != goobj.PkgIdxSelf {
				t.Fatalf("unexpected FuncInfo reference %+v", ref)
			}
			info = r.Data(ref.SymIdx)
		}
	}
	if len(info) < 12 || info[10] != 1 {
		t.Fatalf("missing worker proof in %x", info)
	}
	for _, marker := range []byte{0, 2} {
		info[10] = marker
		write(t, dir, "machine.a", string(data))
		if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "inconsistent shared channel arguments for main.worker") {
			t.Fatalf("marker %d: %v %s", marker, err, out)
		}
	}
}

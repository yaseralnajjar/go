// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package work

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"cmd/go/internal/base"
	"cmd/go/internal/cfg"
	"cmd/go/internal/load"
	"cmd/internal/archive"
	"cmd/internal/goobj"
	"cmd/internal/objabi"
)

// Check before instrumentInit and buildModeInit change the tool flags.
func checkOwnershipFlags() {
	switch {
	case cfg.BuildContext.Compiler != "gc":
		base.Fatalf("go: -ownership requires -compiler=gc, got %s", cfg.BuildContext.Compiler)
	case cfg.BuildRace:
		base.Fatalf("go: -ownership cannot be used with -race")
	case cfg.BuildCover:
		base.Fatalf("go: -ownership cannot be used with -cover")
	case cfg.BuildASan:
		base.Fatalf("go: -ownership cannot be used with -asan")
	case cfg.BuildMSan:
		base.Fatalf("go: -ownership cannot be used with -msan")
	case cfg.BuildBuildmode != "default" && cfg.BuildBuildmode != "exe":
		base.Fatalf("go: -ownership requires an executable build, got -buildmode=%s", cfg.BuildBuildmode)
	}
	if err := objabi.CheckOwnershipTarget(cfg.Goos, cfg.Goarch); err != nil {
		base.Fatalf("go: -ownership %v", err)
	}
}

// Consult the compiler only for raw options mixed with an ownership flag.
// The surrounding spaces keep names such as -I and -importcfg distinct.
func (b *Builder) compilerFlagTakesValue(name string) bool {
	flags := b.toolIDCache.Do("compile -V=ownershipflags", func() string {
		line := queryToolVersion(base.Tool("compile"), "go tool compile", "-V=ownershipflags")
		flags, ok := strings.CutPrefix(strings.TrimSpace(line), "compile value flags ")
		if !ok {
			base.Fatalf("go: parsing go tool compile -V=ownershipflags: unexpected output %q", strings.TrimSpace(line))
		}
		return " " + flags + " "
	})
	return strings.Contains(flags, " -"+name+" ")
}

// Ownership builds use a release version but evolve independently of that
// release. Include the compiler and linker's content IDs in their actions.
func (b *Builder) ownershipToolID(name string) string {
	return b.toolIDCache.Do(name+" -V=ownership", func() string {
		line := queryToolVersion(base.Tool(name), "go tool "+name, "-V=ownership")
		f := strings.Fields(line)
		if len(f) >= 4 && f[0] == name && f[1] == "version" {
			id, ok := strings.CutPrefix(f[len(f)-1], "buildID=")
			if parts := strings.Split(id, buildIDSeparator); ok && len(parts) == 4 && !slices.Contains(parts, "") {
				return parts[3]
			}
		}
		base.Fatalf("go: ownership: go tool %s -V=ownership did not report a tool build ID: %q", name, strings.TrimSpace(line))
		return ""
	})
}

// Compiler flags may opt an individual package into ownership checking,
// including when producing a library without the driver's -ownership flag.
func (b *Builder) ownershipGCFlag(flags []string) bool {
	if !slices.ContainsFunc(flags, func(arg string) bool {
		key, _, _ := strings.Cut(arg, "=")
		return key == "-ownership" || key == "--ownership"
	}) {
		return false
	}
	var checked bool
	for i := 0; i < len(flags); i++ {
		arg := flags[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
			break
		}
		key, value, set := strings.Cut(strings.TrimPrefix(arg, "-"), "=")
		key = strings.TrimPrefix(key, "-")
		if key == "ownership" {
			checked = !set
			if set {
				checked, _ = strconv.ParseBool(value)
			}
		} else if !set && i+1 < len(flags) && b.compilerFlagTakesValue(key) {
			i++
		}
	}
	return checked
}

func (b *Builder) hashOwnershipLink(h io.Writer, a *Action) {
	if cfg.BuildToolchainName != "gc" || !cfg.BuildOwnership && !load.BuildGcflags.Present() {
		return
	}
	if cfg.BuildOwnership || slices.ContainsFunc(a.Deps, func(dep *Action) bool {
		return dep.Package != nil && b.ownershipGCFlag(dep.Package.Internal.Gcflags)
	}) {
		fmt.Fprintf(h, "ownership link %s\n", b.ownershipToolID("link"))
	}
}

// Checked builds need the actual package archive, including on cache hits.
// A cached executable or test result cannot attest to its input object.
func (b *Builder) checkedPackage(p *load.Package) bool {
	return cfg.BuildToolchainName == "gc" && p != nil && (p.Internal.Ownership || b.ownershipGCFlag(p.Internal.Gcflags))
}

// Check the compiler mark and any accompanying assembly, independently
// of how -toolexec forwarded its arguments. The linker repeats the proof
// for direct links and checks the import graph.
func verifyOwnershipArchive(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	a, err := archive.Parse(f, false)
	if err != nil {
		return err
	}
	header := make([]byte, (&goobj.Header{Magic: goobj.Magic}).Size())
	found := false
	var assembly *goobj.OwnershipAssembly
	for _, e := range a.Entries {
		if e.Type == archive.EntryPkgDef {
			continue
		}
		if e.Name != "_go_.o" {
			if assembly == nil {
				return fmt.Errorf("unexpected member %q in checked archive", e.Name)
			}
			r, err := ownershipMember(f, e)
			if err != nil {
				return err
			}
			if err := assembly.Add(r, cfg.Goarch); err != nil {
				return err
			}
			continue
		}
		if found || e.Type != archive.EntryGoObj || e.Obj.Size < int64(len(header)) {
			return errors.New("invalid compiler object")
		}
		if _, err := f.ReadAt(header, e.Obj.Offset); err != nil {
			return err
		}
		obj := goobj.NewReaderFromBytes(header, true)
		if obj == nil || obj.Flags()&goobj.ObjFlagOwnership == 0 {
			return errors.New("compiler object is missing its ownership mark")
		}
		if !obj.Unlinkable() || !bytes.HasPrefix(e.Obj.TextHeader, []byte(objabi.OwnershipLinkHeader())) {
			return errors.New("compiler object requires an ownership-aware linker header")
		}
		if obj.Flags()&goobj.ObjFlagOwnershipAssembly != 0 {
			r, err := ownershipMember(f, e)
			if err != nil {
				return err
			}
			assembly, err = goobj.NewOwnershipAssembly(r)
			if err != nil {
				return err
			}
		}
		found = true
	}
	if !found {
		return errors.New("missing compiler object")
	}
	if assembly != nil {
		return assembly.Complete()
	}
	return nil
}

func ownershipMember(f *os.File, e archive.Entry) (*goobj.Reader, error) {
	if e.Type != archive.EntryGoObj || e.Obj.Size < int64((&goobj.Header{Magic: goobj.Magic}).Size()) {
		return nil, fmt.Errorf("invalid ownership object %q", e.Name)
	}
	data := make([]byte, e.Obj.Size)
	if _, err := f.ReadAt(data, e.Obj.Offset); err != nil {
		return nil, err
	}
	r := goobj.NewReaderFromBytes(data, true)
	if r == nil {
		return nil, fmt.Errorf("invalid ownership object %q", e.Name)
	}
	return r, nil
}

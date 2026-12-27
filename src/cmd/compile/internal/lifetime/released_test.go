// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"bytes"
	"fmt"
	gobuild "go/build"
	"internal/testenv"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestReleased counts the sites that release storage in packages of the
// standard library and in all packages that these import. Each package is
// compiled with the summaries that this compiler has written for its imports.
// Nothing is linked or run.
//
// The test fails if fewer sites release storage than before. A change that
// makes the compiler release more should raise the limits to the new counts,
// which are in the log. If a limit has to go down, the change should say why.
func TestReleased(t *testing.T) {
	c := newChain(t)
	for _, test := range []struct {
		root     string
		released int // by root and the packages of the lines before it, with their imports
		long     bool
	}{
		{"net/url", 881, false},
		{"encoding/json", 1111, false},
		{"net/http", 4264, true},
	} {
		ok := t.Run(test.root, func(t *testing.T) {
			if test.long && testing.Short() {
				t.Skip("compiles many packages")
			}
			c.add(t, test.root)
			for _, what := range slices.Sorted(maps.Keys(c.counts)) {
				t.Logf("%6d %s", c.counts[what], what)
			}
			if n := c.counts["sites released"]; n < test.released {
				t.Errorf("%d sites released in %d packages, want at least %d", n, len(c.exports), test.released)
			}

			// The limit is of use only if the result is always the same.
			out, export := c.compile(t, test.root)
			if out2, export2 := c.compile(t, test.root); !bytes.Equal(out, out2) || !bytes.Equal(export, export2) {
				t.Errorf("the compiler has another result the second time:\n%s\nand\n%s", out, out2)
			}
		})
		if !ok {
			break // the others may need the same packages
		}
	}
}

// A chain is a list of packages of the standard library, each compiled after
// those that it imports.
type chain struct {
	std     gobuild.Context
	dir     string            // for the export data
	config  string            // the importcfg for all packages so far
	exports map[string]string // the files with the export data, by import path
	counts  map[string]int    // the sum of what reportLowered has printed
}

func newChain(t *testing.T) *chain {
	c := &chain{std: gobuild.Default, dir: t.TempDir(), exports: make(map[string]string), counts: make(map[string]int)}
	c.std.GOROOT = testenv.GOROOT(t)
	c.std.GOOS, c.std.GOARCH, c.std.CgoEnabled = "linux", "amd64", false
	c.std.BuildTags = []string{"goownership.nogc", "goownership.heap"} // as releases need them
	return c
}

// load returns the package with the given path.
func (c *chain) load(t *testing.T, path string) *gobuild.Package {
	t.Helper()
	pkg, err := c.std.ImportDir(filepath.Join(c.std.GOROOT, "src", filepath.FromSlash(path)), 0)
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

// add compiles a package after all that it imports, unless that is done.
func (c *chain) add(t *testing.T, path string) {
	t.Helper()
	if c.exports[path] != "" {
		return
	}
	for _, name := range c.load(t, path).Imports {
		if name == "unsafe" {
			continue
		}
		dep := name
		if first, _, _ := strings.Cut(name, "/"); strings.Contains(first, ".") {
			dep = "vendor/" + name
			c.config += fmt.Sprintf("importmap %s=%s\n", name, dep)
		}
		c.add(t, dep)
	}
	out, export := c.compile(t, path)
	c.count(t, out)
	file := filepath.Join(c.dir, strconv.Itoa(len(c.exports))+".a")
	writeFile(t, file, string(export))
	c.exports[path] = file
	c.config += fmt.Sprintf("packagefile %s=%s\n", path, file)
}

// compile compiles a package. It returns what the compiler prints, and the
// export data.
func (c *chain) compile(t *testing.T, path string) (out, export []byte) {
	t.Helper()
	config := filepath.Join(c.dir, "importcfg")
	writeFile(t, config, c.config)
	args := []string{"-p=" + path, "-std", "-d=lowerlifetime=2,lifetime=1", "-importcfg=" + config, "-linkobj=" + os.DevNull}
	pkg := c.load(t, path)
	if len(pkg.SFiles) != 0 {
		args = append(args, "-symabis="+c.symabis(t, pkg, path))
	}
	for _, name := range pkg.GoFiles {
		args = append(args, filepath.Join(pkg.Dir, name))
	}
	return Compile(t, args...)
}

// symabis returns a file that tells the compiler which functions of a package
// are defined or used in assembly.
func (c *chain) symabis(t *testing.T, pkg *gobuild.Package, path string) string {
	t.Helper()
	writeFile(t, filepath.Join(c.dir, "go_asm.h"), "") // the assembler does not need more for this
	file := filepath.Join(c.dir, "symabis")
	cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"tool", "asm", "-p=" + path, "-std", "-gensymabis", "-o", file,
		"-I", c.dir, "-I", filepath.Join(c.std.GOROOT, "pkg", "include"), "-D=GOOS_linux", "-D=GOARCH_amd64", "-D=GOAMD64_v1"}, pkg.SFiles...)...)
	cmd.Dir = pkg.Dir
	cmd.Env = append(cmd.Environ(), "GOOS=linux", "GOARCH=amd64")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("asm -gensymabis %s: %v\n%s", path, err, out)
	}
	return file
}

// count adds the numbers in the report of reportLowered. The packages of the
// runtime release nothing and have no such report.
func (c *chain) count(t *testing.T, out []byte) {
	t.Helper()
	for line := range strings.Lines(string(out)) {
		f := strings.SplitN(strings.TrimSpace(line), ": ", 3)
		if f[0] != "lowered" {
			continue
		}
		list, why := strings.CutPrefix(f[2], "left out: ")
		for item := range strings.SplitSeq(list, ", ") {
			number, what, _ := strings.Cut(item, " ")
			n, err := strconv.Atoi(number)
			if err != nil {
				t.Fatalf("unexpected line: %s", line)
			}
			if why {
				what = "left out: " + what
			}
			c.counts[what] += n
		}
	}
}

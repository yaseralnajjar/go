// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These ordinary Go programs exercise the language and semantic examples
// used in the roadmap. A change in acceptance must be accompanied by a
// change in the corresponding proof and coverage expectations.
func TestOwnershipCorpus(t *testing.T) {
	for _, group := range []struct {
		name  string
		count int
	}{{"language", 24}, {"semantics", 10}} {
		t.Run(group.name, func(t *testing.T) {
			programs, err := filepath.Glob(filepath.Join("testdata", "corpus", group.name, "*.go"))
			if err != nil || len(programs) != group.count {
				t.Fatalf("found %d of %d examples: %v", len(programs), group.count, err)
			}
			for _, path := range programs {
				name := strings.TrimSuffix(filepath.Base(path), ".go")
				t.Run(name, func(t *testing.T) {
					checkCorpusProgram(t, path)
				})
			}
		})
	}
}

func checkCorpusProgram(t *testing.T, path string) {
	t.Helper()
	dir := setup(t)
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		out, err := build(t, dir, flags...)
		if err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v, output %q", flags, err, out)
		}
	}
}

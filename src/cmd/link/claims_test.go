// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestClaims checks that a program does not link if only some of its packages count
// the claims on heap objects.
func TestClaims(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("claims have been tested on linux/amd64 only")
	}
	testenv.MustHaveGoBuild(t)
	t.Parallel()

	dir := t.TempDir()
	src := filepath.Join(dir, "x.go")
	if err := os.WriteFile(src, []byte("package main\nfunc main() {}\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	const tags = "-tags=goownership.nogc,goownership.heap,goownership.claims"
	for _, test := range []struct {
		name string
		args []string
		want string // the error, or "" if there is none
	}{
		{"neither", nil, ""},
		{"both", []string{tags, "-gcflags=all=-d=ownclaims=1"}, ""},
		{"runtime", []string{tags}, "does not count the claims"},
		{"unchecked", []string{tags, "-ldflags=-f"}, ""},
		{"main", []string{tags, "-gcflags=-d=ownclaims=1"}, "does not count the claims"},
		{"packages", []string{"-gcflags=all=-d=ownclaims=1"}, "counts the claims on heap objects, but the runtime does not"},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"build", "-buildvcs=false", "-o=" + filepath.Join(dir, test.name)}, test.args...)
			cmd := goCmd(t, append(args, src)...)
			cmd.Env = append(cmd.Env, "CGO_ENABLED=0")
			out, err := cmd.CombinedOutput()
			if (err == nil) != (test.want == "") || !strings.Contains(string(out), test.want) {
				t.Errorf("got %v and the output below, want %q\n%s", err, test.want, out)
			}
		})
	}
}

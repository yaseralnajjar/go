// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package gc_test

import (
	"bytes"
	"context"
	"fmt"
	"internal/testenv"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestLowerLifetimeApps runs a program that does many ordinary kinds of work,
// without a garbage collector and with releases. It checks that each writes the
// same as with the ordinary compiler, also if released memory is overwritten, and
// that a round of it does not leave more objects behind than is known.
func TestLowerLifetimeApps(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles net/http")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the test has a compiler for linux/amd64")
	}
	testenv.MustHaveGoBuild(t)
	dir := t.TempDir()
	ordinary, lowered := filepath.Join(dir, "ordinary"), filepath.Join(dir, "lowered")
	build := testenv.Command(t, testenv.GoToolPath(t), "build", "-buildvcs=false", "-o="+ordinary, "./testdata/apps")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", build, err, out)
	}
	buildAll(t, ".", "-o="+lowered, "./testdata/apps")

	// Lower the limits when the compiler releases more.
	for _, test := range []struct {
		app   string
		limit float64 // objects for each round
	}{
		{"words", 27}, {"csv", 27}, {"build", 12}, {"numbers", 5}, {"dates", 18}, {"regexp", 51}, {"template", 38},
		{"json", 35.3}, {"jsonstream", 42.1}, {"gzip", 28.7}, {"digest", 18},
		{"lru", 35}, {"tree", 19}, {"trie", 119.2}, {"queue", 11},
		{"workers", 24.5}, {"group", 25}, {"cancel", 7}, {"timeout", 9},
		{"errors", 35}, {"recover", 17.6}, {"shapes", 13}, {"generics", 39}, {"iterators", 35.6},
		{"files", 81.2},
		{"client", 267}, // 266.0 to 266.8, depending on the order in which its goroutines run
	} {
		t.Run(test.app, func(t *testing.T) {
			want, _ := runApp(t, ordinary, "", test.app)
			for _, debug := range []string{"", "clobberfree=1"} {
				got, left := runApp(t, lowered, debug, test.app)
				if got != want {
					t.Errorf("with GODEBUG=%s:\n%s\nwant:\n%s", debug, got, want)
				}
				var objects float64
				if _, err := fmt.Sscanf(left, "leaves %f objects", &objects); err != nil {
					t.Fatalf("unexpected output %q: %v", left, err)
				}
				// A few objects more in all rounds together do not matter.
				if objects > test.limit+0.2 {
					t.Errorf("with GODEBUG=%s, each round leaves %.2f objects, want at most %.1f", debug, objects, test.limit)
				} else {
					t.Logf("with GODEBUG=%s, each round leaves %.2f objects", debug, objects)
				}
			}
		})
	}
}

// runApp runs one app of the program. It returns what the rounds have written, and
// what the program says about the objects that they leave.
func runApp(t *testing.T, exe, debug, app string) (stdout, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := testenv.CommandContext(t, ctx, exe, app)
	cmd.Env = append(cmd.Environ(), "GODEBUG="+debug)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		t.Fatalf("GODEBUG=%s %v: %v\n%s\n%.8000s", debug, cmd, err, out.Bytes(), errs.Bytes())
	}
	return out.String(), errs.String()
}

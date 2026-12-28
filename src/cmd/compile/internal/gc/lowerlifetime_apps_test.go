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
	"testing"
	"time"
)

// apps are the kinds of work that testdata/apps does, with the number of objects
// that each round leaves behind. Lower the limits when the compiler releases
// more.
var apps = []struct {
	name              string
	released, claimed float64
}{
	{"words", 27, 0}, {"csv", 27, 0}, {"build", 12, 0}, {"numbers", 5, 0}, {"dates", 18, 0}, {"regexp", 51, 0}, {"template", 38, 0},
	{"json", 35.3, 0.1}, // with claims, only what its cache of strings still gets
	{"jsonstream", 42.1, 0}, {"gzip", 28.7, 0}, {"digest", 18, 0},
	{"lru", 35, 13}, // the ring of a container/list
	{"tree", 19, 0}, {"trie", 119.2, 0}, {"queue", 11, 0},
	{"workers", 24.5, 0}, {"group", 25, 0}, {"cancel", 7, 0}, {"timeout", 9, 0}, {"errors", 35, 0},
	{"recover", 17.6, 1}, // claims of frames that a panic unwinds
	{"shapes", 13, 0}, {"generics", 39, 0}, {"iterators", 35.6, 0},
	{"files", 81.2, 6},
	{"client", 267, 60}, // 266.0 to 266.8 without claims, depending on the order in which its goroutines run
}

// TestLowerLifetimeApps runs the apps with releases.
func TestLowerLifetimeApps(t *testing.T) { testApps(t, released) }

// TestClaimsApps runs the apps with claims.
func TestClaimsApps(t *testing.T) { testApps(t, claimed) }

// testApps runs a program that does many ordinary kinds of work, without a
// garbage collector. It checks that each writes the same as with the ordinary
// compiler, also if released memory is overwritten, and that a round of it does
// not leave more objects behind than is known.
func testApps(t *testing.T, mode buildMode) {
	if testing.Short() {
		t.Skip("compiles net/http")
	}
	dir := t.TempDir()
	ordinary, lowered := filepath.Join(dir, "ordinary"), filepath.Join(dir, "lowered")
	buildAll(t, mode, ".", "-o="+lowered, "./testdata/apps")
	build := testenv.Command(t, testenv.GoToolPath(t), "build", "-buildvcs=false", "-o="+ordinary, "./testdata/apps")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", build, err, out)
	}

	for _, app := range apps {
		limit := app.released
		if mode == claimed {
			limit = app.claimed
		}
		t.Run(app.name, func(t *testing.T) {
			want, _ := runApp(t, ordinary, "", app.name)
			for _, debug := range []string{"", "clobberfree=1"} {
				got, left := runApp(t, lowered, debug, app.name)
				if got != want {
					t.Errorf("with GODEBUG=%s:\n%s\nwant:\n%s", debug, got, want)
				}
				var objects float64
				if _, err := fmt.Sscanf(left, "leaves %f objects", &objects); err != nil {
					t.Fatalf("unexpected output %q: %v", left, err)
				}
				// A few objects more in all rounds together do not matter.
				if objects > limit+0.2 {
					t.Errorf("with GODEBUG=%s, each round leaves %.2f objects, want at most %.1f", debug, objects, limit)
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

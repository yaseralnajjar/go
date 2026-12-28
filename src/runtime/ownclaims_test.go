// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"internal/testenv"
	"os/exec"
	"strings"
	"testing"
)

// ownClaimsTags selects the runtime that counts the claims on each object.
const ownClaimsTags = ownHeapTags + ",goownership.claims"

// ownClaimsTests are the parts of testprogclaims that print OK at the end.
var ownClaimsTests = []string{"Basic", "Shapes", "List", "Goroutines", "Channels", "Atomics", "Calls", "Finalizers", "Keepers", "Preempt", "Timers"}

func buildOwnClaims(t *testing.T) string {
	// The program counts its claims itself, so the linker must not check that the
	// compiler does.
	exe, err := buildTestProg(t, "testprogclaims", ownClaimsTags, "-ldflags=-f")
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// runOwnClaims runs a part of testprogclaims and returns its output.
func runOwnClaims(t *testing.T, exe string, env string, args ...string) string {
	cmd := testenv.CleanCmdEnv(testenv.Command(t, exe, args...))
	if env != "" {
		cmd.Env = append(cmd.Env, env)
	}
	out, err := cmd.CombinedOutput()
	if _, ok := err.(*exec.ExitError); err != nil && !ok {
		t.Fatal(err)
	}
	return string(out)
}

// TestOwnClaims checks that the runtime frees an object when its last claim is
// given up, and not before. The compiler does not take part. With clobberfree, an
// object that is freed too early does not look right any more.
func TestOwnClaims(t *testing.T) {
	exe := buildOwnClaims(t)
	for _, env := range []string{"", "GODEBUG=clobberfree=1"} {
		for _, name := range ownClaimsTests {
			t.Run(name+env, func(t *testing.T) {
				out := runOwnClaims(t, exe, env, name)
				if !strings.HasSuffix(out, "OK\n") {
					t.Fatalf("output:\n%s\nwant OK at the end", out)
				}
				t.Logf("output:\n%s", out)
			})
		}
	}
}

// TestOwnClaimsInvalid checks that wrong uses of claims stop the program.
func TestOwnClaimsInvalid(t *testing.T) {
	exe := buildOwnClaims(t)
	for _, tt := range []struct{ name, want string }{
		{"Release", "ownrelease: object is dead"},
		{"ReleaseLast", "ownrelease: object is dead"},
		{"Retain", "ownretain: object is dead"},
		{"Store", "ownretain: object is dead"},
		{"Slot", "ownrelease: object is dead"},
		{"Large", "ownrelease: not an allocated object"},
		{"Pinned", "ownrelease: object is pinned"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := runOwnClaims(t, exe, "", "Invalid", tt.name)
			if !strings.Contains(out, "fatal error: "+tt.want+"\n") {
				t.Errorf("output:\n%s\nwant: %s", out, tt.want)
			}
		})
	}
}

// TestOwnClaimsCosts logs what the operations cost.
func TestOwnClaimsCosts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode; only measures")
	}
	t.Logf("output:\n%s", runOwnClaims(t, buildOwnClaims(t), "", "Costs"))
}

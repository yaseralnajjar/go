// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// A failed test may still own a result. Check the release happens before
// the failure is reported, the next test starts with a fresh T, and the
// final exit status is distinct from a runtime trap.
func TestOwnershipTestMain(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main_test.go", `package example
import "testing"

func cell(n int) *int { return new(n) }

func TestFirst(t *testing.T){
 p:=cell(17)
 if *p==17 {t.Fail()}
}

func TestSecond(t *testing.T){
 if t.Failed(){t.Fail();return}
 p:=cell(23)
 if *p!=23{t.Fail()}
}
`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		args := []string{"test", "-buildvcs=false", "-ownership", "-c", "-o", "checked.test", overlay}
		cmd := testenv.Command(t, testenv.GoToolPath(t), append(args, flags...)...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GOAMD64=v1", "GOFLAGS=", "CGO_ENABLED=0", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("compile %v: %v\n%s", flags, err, out)
		}
		run := testenv.Command(t, filepath.Join(dir, "checked.test"))
		out, err := run.CombinedOutput()
		if err == nil || run.ProcessState == nil || run.ProcessState.ExitCode() != 1 {
			t.Fatalf("%v: want test failure (1), got %v: %q", flags, err, out)
		}
		// Each generation consists of two 32-byte events.
		const failure = "--- FAIL: TestFirst\n"
		if len(out) != 128+len(failure)+len("FAIL\n") || string(out[64:64+len(failure)]) != failure {
			t.Fatalf("%v: unexpected event sequence %q", flags, out)
		}
		out = append(out[:64], out[64+len(failure):]...)
		stats, err := readLedger(bytes.NewReader(out), "FAIL\n", func(g generation, word uint64) {
			if g.size != 8 || (g.id != 1 || word != 17) && (g.id != 2 || word != 23) {
				t.Errorf("unexpected retirement %+v: %d", g, word)
			}
		})
		if err != nil || stats.acquired != 2 || stats.peakObjects != 1 {
			t.Fatalf("%v: %+v, %v", flags, stats, err)
		}
	}
}

// Calls to the test operations are private to checked testdeps. A
// normal checked program may neither change its result nor bypass the
// test wrapper via a reference in another runtime function.
func TestPrivateTestOperations(t *testing.T) {
	const anchor = `func ownershipWriteInt(v uint64, signed, newline bool) {`
	for _, tc := range []struct{ name, call, want string }{
		{"write status", "ownershipProcess.status = 1", "references private process state"},
		{"read argc", "if ownershipProcess.argc==0 {return}", "references private process state"},
		{"failure", "ownershipTestFail()", "invalid test operation"},
		{"arguments", "if ownershipTestArgs(){return}", "invalid test operation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func report(i int){println(i)}
func main(){report(1)}`)
			overlay := runtimeSourceOverlay(t, "ownership_string_linux_amd64.go", [2]string{anchor, anchor + "\n" + tc.call})
			out, err := build(t, dir, "-ownership", overlay)
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}

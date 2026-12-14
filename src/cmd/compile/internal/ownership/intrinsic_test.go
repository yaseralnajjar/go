// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// The panic in the source body of boolToUint8 is a fallback for an
// intrinsic that produces one byte. Adding a second result to that call
// used to make SSA try to select a tuple field from a scalar.
func TestIntrinsicResultConvention(t *testing.T) {
	dir := setup(t)
	const pkg = "crypto/internal/constanttime"
	source := filepath.Join(testenv.GOROOT(t), "src", pkg, "constant_time.go")
	for _, opts := range [][]string{nil, {"-N", "-l"}} {
		args := []string{"tool", "compile", "-p", pkg, "-complete", "-o", "out.o"}
		args = append(args, opts...)
		run := func(flags ...string) (string, error) {
			cmd := testenv.Command(t, testenv.GoToolPath(t), append(append(args, flags...), source)...)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		if out, err := run(); err != nil {
			t.Fatalf("ordinary: %v %s", err, out)
		}
		out, err := run("-ownership")
		if err == nil || !strings.Contains(out, "ownership: cannot change the result convention of an intrinsic") || strings.Contains(out, "internal compiler error") {
			t.Fatalf("checked %v: %v %s", opts, err, out)
		}
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

// A forwarded literal error has no dynamic payload. Any ownership
// allocation, resize or free adds a binary record to the result marker.
func TestErrorFlowLedger(t *testing.T) {
	for _, name := range []string{"errorflow", "readloop", "readfull", "interfaceparams", "mixedread"} {
		t.Run(name, func(t *testing.T) { checkStaticErrors(t, name) })
	}
}

func checkStaticErrors(t *testing.T, name string) {
	dir := setup(t)
	src, err := os.ReadFile(filepath.Join("testdata", "bench", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("unexpected result or allocation: %v %q", err, out[:min(len(out), 128)])
		}
	}
}

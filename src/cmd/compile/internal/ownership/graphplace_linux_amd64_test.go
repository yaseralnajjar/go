// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"os"
	"testing"
)

// A closed graph must leave no heap traffic even across the loop
// back edge. Use the completion marker as the entire expected trace.
func TestClosedGraphLedger(t *testing.T) {
	dir := setup(t)
	prog, err := os.ReadFile("testdata/bench/graphqueue/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(prog))
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(in io.Reader) error {
		data, err := io.ReadAll(in)
		if err == nil && string(data) != "ok\n" {
			return fmt.Errorf("expected only the completion marker, got %d bytes: %.32q", len(data), data)
		}
		return err
	})
}

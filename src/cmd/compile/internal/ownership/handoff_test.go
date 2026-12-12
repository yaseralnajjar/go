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

// The two sends and two receives impose a partial order. Either G may
// run first after launch, and the worker need not run again after its
// second value has been received and main returns.
func checkHandoffTrace(t *testing.T, data []byte) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 || lines[0] != "evaluated" || lines[1] != "evaluated" {
		t.Fatalf("arguments were not evaluated in the parent:\n%s", data)
	}
	requires := map[string][]string{
		"parent starts":          nil,
		"worker starts":          nil,
		"first send returned":    {"worker starts", "parent starts"},
		"first receive returned": {"worker starts", "parent starts"},
		"second send returned":   {"first send returned", "first receive returned"},
		"pass":                   {"first send returned", "first receive returned"},
	}
	seen := make(map[string]bool)
	for _, line := range lines[2:] {
		prior, ok := requires[line]
		if !ok || seen[line] {
			t.Fatalf("unexpected or repeated event %q:\n%s", line, data)
		}
		for _, before := range prior {
			if !seen[before] {
				t.Fatalf("%q occurred before %q:\n%s", line, before, data)
			}
		}
		seen[line] = true
	}
	if !seen["pass"] {
		t.Fatalf("missing successful second receive:\n%s", data)
	}
}

// Run the ordinary toolchain as a control for the first shared-channel
// program. The same oracle can be used for ownership builds when the
// compiler admits the direct go statement and the worker's channel.
func TestWorkerHandoffReference(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "leaf/worker.go"} {
		data, err := os.ReadFile(filepath.Join("testdata", "handoff", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	if out, err := build(t, dir); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, cpu := range []string{"1", "2", "4"} {
		for range 8 {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Env = append(cmd.Environ(), "GOMAXPROCS="+cpu)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("GOMAXPROCS=%s: %v\n%s", cpu, err, out)
			}
			checkHandoffTrace(t, out)
		}
	}
}

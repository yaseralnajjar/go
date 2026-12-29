// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComm(t *testing.T) {
	dir := streamProgram(t, "comm")
	overlay := ledgerOverlay(t)
	// Empty lines are real messages. Duplicate counts need not match.
	// Both readers span a block boundary and finish at different times.
	long := strings.Repeat("z", 32769)
	left := "\n\x00\na\na\nb\n" + long + "\n\xff"
	right := "\n\x00\na\nb\nb\nc\n" + long
	want := "\t\t\n\t\t\x00\n\t\ta\na\n\t\tb\n\tb\n\tc\n\t\t" + long + "\n\xff\n"
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkCommFailures(t, dir, flags)
		for _, tc := range []struct{ name, left, right, want string }{
			{"columns", left, right, want},
			{"drain left", strings.Repeat("a\n", 8192), "", strings.Repeat("a\n", 8192)},
			{"drain right", "", strings.Repeat("b\n", 8192), strings.Repeat("\tb\n", 8192)},
			{"both", strings.Repeat("c\n", 8192), strings.Repeat("c\n", 8192), strings.Repeat("\t\tc\n", 8192)},
		} {
			path := filepath.Join(dir, "right")
			if err := os.WriteFile(path, []byte(tc.right), 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			cmd.ExtraFiles = []*os.File{file}
			cmd.Stdin = strings.NewReader(tc.left)
			var log bytes.Buffer
			cmd.Stderr = &log
			out, err := cmd.Output()
			cancel()
			file.Close()
			if err != nil || string(out) != tc.want {
				t.Fatalf("%s %v: %v, got %d bytes, want %d", tc.name, flags, err, len(out), len(tc.want))
			}
			if flags == nil {
				if log.Len() != 0 {
					t.Fatalf("%s: %s", tc.name, &log)
				}
				continue
			}
			// Supply the verified first output line as the completion marker.
			first := out[:bytes.IndexByte(out, '\n')+1]
			stats, err := readLedger(io.MultiReader(&log, bytes.NewReader(first)), string(first), func(generation, uint64) {})
			// Two eight-slot queues, two pending sends, two active lines,
			// their descriptors, the I/O buffers and transient growth storage.
			if err != nil || stats.peakObjects > 48 || stats.peakBytes > 512<<10 {
				t.Fatalf("%s %v: %+v: %v", tc.name, flags, stats, err)
			}
			t.Logf("%s %v: %+v", tc.name, flags, stats)
		}
	}
}

// A directory is unreadable as a byte stream. A read-only descriptor
// rejects the first output block while both queues still have work.
func checkCommFailures(t *testing.T, dir string, flags []string) {
	t.Helper()
	path := filepath.Join(dir, "lines")
	if err := os.WriteFile(path, bytes.Repeat([]byte("a\n"), 16384), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ right, want string }{
		{dir, "comm: read failed\n"},
		{path, "comm: write failed\n"},
	} {
		left, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		right, err := os.Open(tc.right)
		if err != nil {
			left.Close()
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
		cmd.Stdin = left
		cmd.ExtraFiles = []*os.File{right}
		if tc.right == path {
			cmd.Stdout = left
		}
		var log bytes.Buffer
		cmd.Stderr = &log
		err = cmd.Run()
		cancel()
		right.Close()
		left.Close()
		if err != nil {
			t.Fatalf("%v: %v", flags, err)
		}
		if flags == nil {
			if log.String() != tc.want {
				t.Fatalf("got %q, want %q", log.String(), tc.want)
			}
			continue
		}
		stats, err := readLedger(&log, tc.want, func(generation, uint64) {})
		if err != nil || stats.peakObjects > 48 {
			t.Fatalf("%v %q: allocations %+v: %v", flags, tc.want, stats, err)
		}
	}
}

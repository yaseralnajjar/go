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

func TestEditDistance(t *testing.T) {
	dir := streamProgram(t, "editdist")
	full := strings.Repeat("x", 4095)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ input, want string }{
			{"", ""},
			{"kitten\tsitting\nabc\tabc\na\tb\n\t\nlong\t\n\txyz", "3\n0\n1\n0\n4\n3\n"},
			{"\x00\xff\t\xff\x00\n", "2\n"},
			{strings.Repeat("x\t"+full+"\n", 5), strings.Repeat("4094\n", 5)},
			{"a\tb\tc", "editdist: extra tab\n"},
			{"bad", "editdist: missing tab\n"},
			{full + "x\ty", "editdist: field too long\n"},
			{"x\t" + full + "y", "editdist: field too long\n"},
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = strings.NewReader(tc.input)
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want {
				t.Fatalf("%v on %d bytes: %v, got %q, want %q", flags, len(tc.input), err, out, tc.want)
			}
		}
	}
}

func TestEditDistanceRelease(t *testing.T) {
	dir := streamProgram(t, "editdist")
	overlay := ledgerOverlay(t)
	const records = 64
	const rowBytes = 4096 * 8
	line := "x\t" + strings.Repeat("x", 4095) + "\n"
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		// The malformed final record provides a single marker on stderr
		// and exercises early return with both input buffers still live.
		cmd.Stdin = strings.NewReader(strings.Repeat(line, records) + "bad")
		var log bytes.Buffer
		cmd.Stderr = &log
		out, err := cmd.Output()
		if err != nil || string(out) != strings.Repeat("4094\n", records) {
			t.Fatalf("%v: %v, got %q", flags, err, out)
		}
		rows := 0
		stats, err := readLedger(&log, "editdist: missing tab\n", func(g generation, _ uint64) {
			if g.size == rowBytes {
				rows++
			}
		})
		// Two working rows plus space for input, output and buffer growth.
		if err != nil || rows != 2*records || stats.peakBytes > 3*rowBytes {
			t.Fatalf("%v: %d retired rows, ledger %+v, %v", flags, rows, stats, err)
		}
	}
}

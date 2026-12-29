// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStereoSplit(t *testing.T) {
	dir := streamProgram(t, "stereosplit")
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, size := range []int{0, 1, 32770, 32771, 32772, 4 << 20} {
			data := make([]byte, size)
			for i := range data {
				data[i] = byte(i*29 + i/257)
			}
			var left, right []byte
			for i := 0; i+4 <= size; i += 4 {
				left = append(left, data[i:i+2]...)
				right = append(right, data[i+2:i+4]...)
			}
			path := filepath.Join(dir, "right.pcm")
			dst, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			cmd.ExtraFiles = []*os.File{dst}
			cmd.Stdin = bytes.NewReader(data)
			var log bytes.Buffer
			cmd.Stderr = &log
			out, err := cmd.Output()
			cancel()
			closeErr := dst.Close()
			other, readErr := os.ReadFile(path)
			if err != nil || closeErr != nil || readErr != nil || !bytes.Equal(left, out) || !bytes.Equal(right, other) {
				t.Fatalf("%v input %d: left %d, right %d, want %d each, run %v, close %v, read %v", flags, size, len(out), len(other), len(left), err, closeErr, readErr)
			}
			marker := ""
			if size%4 != 0 {
				marker = "stereosplit: incomplete frame\n"
			}
			// Without a complete frame the two output slices stay nil.
			// The input buffer can stay on the stack, leaving no events.
			if size < 4 && log.String() == marker {
				continue
			}
			if flags == nil {
				if log.String() != marker {
					t.Fatalf("input %d: %q", size, log.String())
				}
				continue
			}
			if marker == "" {
				// Both outputs have been verified and the process has exited.
				marker = "complete\n"
				log.WriteString(marker)
			}
			stats, err := readLedger(&log, marker, func(generation, uint64) {})
			// Bound the input, two queues of depth two, active writers,
			// both pending results and one replacement during growth.
			if err != nil || stats.peakBytes > 10*32768 {
				t.Fatalf("%v input %d: allocations %+v, %v", flags, size, stats, err)
			}
			t.Logf("%v input %d: %+v", flags, size, stats)
		}
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"
)

func TestUTF16Stream(t *testing.T) {
	// At byte 32767 the reader has a high surrogate and half of
	// the low surrogate. Further reads split the pattern repeatedly.
	prefix := bytes.Repeat([]byte{'a', 0}, 16382)
	units := []byte{0x3d, 0xd8, 0, 0xde, 0, 0xdc, 0, 0xd8, 'b', 0, 0, 0}
	input := append(prefix, bytes.Repeat(units, 1<<17)...)
	input = append(input, 0, 0xd8, 0x41)
	want := bytes.Repeat([]byte("a"), 16382)
	want = append(want, bytes.Repeat([]byte("😀��b\x00"), 1<<17)...)
	want = append(want, "��"...)
	// One input, four blocks (two queued, producer, consumer),
	// growth, decoded runes, UTF-8 and the output byte copy.
	checkUTFStream(t, "utf16le", input, want, 512<<10)
}

func TestUTF8To16Stream(t *testing.T) {
	// Complete a four-byte rune on the second read. Check malformed
	// prefixes, embedded NULs and a final incomplete rune against
	// whole-input conversion, independently of the chunk boundaries.
	input := bytes.Repeat([]byte{'x'}, 32764)
	input = append(input, bytes.Repeat([]byte("😀水π\x00\xc0\xaf\xed\xa0\x80"), 1<<17)...)
	input = append(input, 0xf0, 0x9f, 0x98)
	var want []byte
	for _, word := range utf16.Encode([]rune(string(input))) {
		want = binary.LittleEndian.AppendUint16(want, word)
	}
	// The queue now holds runes. Include the reusable input and
	// the simultaneous word and packed byte arrays.
	checkUTFStream(t, "utf8to16", input, want, 1280<<10)
}

func checkUTFStream(t *testing.T, name string, input, want []byte, limit uint64) {
	t.Helper()
	dir := streamProgram(t, name)
	overlay := ledgerOverlay(t)
	path := filepath.Join(dir, "stream")
	if err := os.WriteFile(path, input, 0600); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, fail := range []bool{false, true} {
			src, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			var out, log bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
			cmd.Stdin, cmd.Stdout, cmd.Stderr = src, &out, &log
			marker := ""
			if fail {
				// A read-only descriptor makes the first write fail.
				// The worker must still drain and release the entire queue.
				cmd.Stdout = src
				marker = name + ": write failed\n"
			}
			err = cmd.Run()
			cancel()
			src.Close()
			if err != nil || !fail && !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("%v write failure %v: %v, got %d output bytes", flags, fail, err, out.Len())
			}
			if flags == nil {
				if log.String() != marker {
					t.Fatalf("ordinary: %q", log.String())
				}
				continue
			}
			if marker == "" {
				marker = "complete\n"
				log.WriteString(marker)
			}
			stats, err := readLedger(&log, marker, func(generation, uint64) {})
			if err != nil || stats.peakBytes > limit {
				t.Fatalf("%v write failure %v: %+v, %v", flags, fail, stats, err)
			}
			t.Logf("%v write failure %v: %+v", flags, fail, stats)
		}
	}
}

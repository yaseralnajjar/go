// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bytefreqProgram(t *testing.T) string {
	t.Helper()
	dir := setup(t)
	src, err := os.ReadFile("testdata/bytefreq/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	return dir
}

func TestBytefreq(t *testing.T) {
	dir := bytefreqProgram(t)
	var alphabet [256]byte
	for i := range alphabet {
		alphabet[i] = byte(i)
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, input := range [][]byte{nil, {0, 255, 0}, bytes.Repeat(alphabet[:], 32), append(bytes.Repeat(alphabet[:], 1024), 255)} {
			var want bytes.Buffer
			for _, b := range alphabet {
				if n := bytes.Count(input, []byte{b}); n != 0 {
					fmt.Fprintf(&want, "%d %d\n", b, n)
				}
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || stderr.Len() != 0 || !bytes.Equal(out, want.Bytes()) {
				t.Fatalf("%v %d bytes: %v, got %q, want %q, stderr %q", flags, len(input), err, out, &want, &stderr)
			}
		}
	}
}

// A regular file makes every successful read except EOF fill a block.
// Opening the directory as input exercises cancellation via a read error.
// Both exits join all four workers before the last histogram is released.
func TestBytefreqRelease(t *testing.T) {
	testBytefreqRelease(t, bytefreqProgram(t))
}

// Launch the same four counters through two intermediate workers.
// No counter may require its input to remain open. Both the normal
// end of input and a concurrent cancellation can race with startup.
func TestNestedBytefreqRelease(t *testing.T) {
	dir := bytefreqProgram(t)
	src, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	const direct = "for range workers {\n\t\tgo count(in, stop, out)"
	if strings.Count(string(src), direct) != 1 {
		t.Fatal("missing counter launch")
	}
	nested := strings.Replace(string(src), direct, "for range workers/2 {\n\t\tgo start(in, stop, out)", 1)
	write(t, dir, "main.go", nested+`
func start(in <-chan *block,stop <-chan bool,out chan<- *histogram){
 for range 2{go count(in,stop,out)}
}`)
	testBytefreqRelease(t, dir)
}

func testBytefreqRelease(t *testing.T, dir string) {
	t.Helper()
	const blocks = 256
	input := filepath.Join(dir, "input")
	if err := os.WriteFile(input, bytes.Repeat([]byte{'x'}, 8192*blocks), 0600); err != nil {
		t.Fatal(err)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, tc := range []struct {
			path, want string
			reads      int
		}{
			{input, fmt.Sprintf("120 %d\n", blocks*8192), blocks + 1},
			{dir, "bytefreq: read failed\n", 1},
		} {
			f, err := os.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = f
			log, err := cmd.CombinedOutput()
			f.Close()
			if err != nil {
				t.Fatalf("%v %s: %v", flags, tc.path, err)
			}
			var reads, histograms int
			stats, err := readLedger(bytes.NewReader(log), tc.want, func(g generation, _ uint64) {
				switch g.size {
				case 8192 + 8:
					reads++
				case 256 * 8:
					histograms++
				}
			})
			// One block per worker and queue slot, one at the reader
			// and one histogram per worker.
			if err != nil || reads != tc.reads || histograms != 4 || stats.acquired != stats.released || stats.peakObjects > 4+4+1+4 {
				t.Fatalf("%v %s: %d blocks, %d histograms, %+v, %v", flags, tc.path, reads, histograms, stats, err)
			}
		}
	}
}

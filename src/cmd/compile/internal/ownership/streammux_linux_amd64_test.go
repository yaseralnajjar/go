// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bufio"
	"bytes"
	"context"
	"internal/testenv"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Keep stdin open but idle until the other worker has delivered a frame.
// Once both readers run, any interleaving must preserve each byte stream.
func TestStreamMux(t *testing.T) {
	dir := streamProgram(t, "streammux")
	left := bytes.Repeat([]byte("A\n\xff\x00"), 300001)
	right := bytes.Repeat([]byte("B 7\n\x00"), 400003)
	input := filepath.Join(dir, "second")
	if err := os.WriteFile(input, right, 0600); err != nil {
		t.Fatal(err)
	}
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"))
		r, err := os.Open(input)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		cmd.ExtraFiles = []*os.File{r}
		var log bytes.Buffer
		cmd.Stderr = &log
		in, err := cmd.StdinPipe()
		if err != nil {
			cancel()
			r.Close()
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			cancel()
			r.Close()
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			r.Close()
			t.Fatal(err)
		}
		r.Close()
		reader := bufio.NewReader(out)
		first, err := reader.ReadString('\n')
		wrote := make(chan error, 1)
		go func() {
			_, err := in.Write(left)
			in.Close()
			wrote <- err
		}()
		rest, readErr := io.ReadAll(reader)
		waitErr := cmd.Wait()
		cancel()
		if writeErr := <-wrote; err != nil || writeErr != nil || readErr != nil || waitErr != nil {
			t.Fatalf("%v: header %v, write %v, read %v, wait %v", flags, err, writeErr, readErr, waitErr)
		}
		if len(first) < 4 || first[0] != 'B' {
			t.Fatalf("first frame %q", first)
		}
		want := map[byte][]byte{'A': left, 'B': right}
		for stream := append([]byte(first), rest...); len(stream) > 0; {
			header, body, ok := bytes.Cut(stream, []byte{'\n'})
			if !ok || len(header) < 3 || header[1] != ' ' {
				t.Fatalf("malformed frame in %d bytes", len(stream))
			}
			src := header[0]
			n, err := strconv.Atoi(string(header[2:]))
			if err != nil || n < 1 || n > 32768 || n > len(want[src]) || n > len(body) || !bytes.Equal(body[:n], want[src][:n]) {
				t.Fatalf("invalid frame %q, %d bytes left", header, len(want[src]))
			}
			want[src] = want[src][n:]
			stream = body[n:]
		}
		if len(want['A'])+len(want['B']) != 0 {
			t.Fatal("truncated stream")
		}
		if flags == nil {
			if log.Len() != 0 {
				t.Fatalf("stderr: %s", &log)
			}
			continue
		}
		// Use the verified first line from stdout as the program marker.
		// Two two-slot queues, two pending sends and the active frame
		// must bound storage independently of the number of input bytes.
		stats, err := readLedger(io.MultiReader(&log, bytes.NewBufferString(first)), first, func(generation, uint64) {})
		if err != nil || stats.acquired != stats.released || stats.peakBytes > 8*32768 {
			t.Fatalf("%v: allocations %+v, %v", flags, stats, err)
		}
	}
}

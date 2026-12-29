// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
)

var command = flag.String("command", "", "path to the logdigest executable to test")

func executable(t testing.TB) string {
	t.Helper()
	if *command != "" {
		return *command
	}
	path := filepath.Join(t.TempDir(), "logdigest")
	if out, err := exec.Command("go", "build", "-o", path, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return path
}

// Use Scanner and the stock JSON encoder as an independent oracle. A final
// record need not have a newline, and CRLF contributes no bytes to the hash.
func reference(t testing.TB, data []byte) []byte {
	t.Helper()
	var result struct {
		Valid, Invalid int
		Digest         uint64
	}
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(nil, len(data)+1)
	for s.Scan() {
		if json.Valid(s.Bytes()) {
			result.Valid++
			result.Digest += xxhash.Sum64(s.Bytes())
		} else {
			result.Invalid++
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(result); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func run(t testing.TB, path string, data, want []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Equal(out, want) {
		t.Fatalf("input length %d: %v, output %q, want %q", len(data), err, out, want)
	}
}

func events(n int) []byte {
	return bytes.Repeat([]byte("{\"city\":\"東京\",\"status\":200}\r\n[0,false]\n{\"bad\":\n\n"), n)
}

func TestStream(t *testing.T) {
	path := executable(t)
	for _, data := range [][]byte{nil, []byte("\n\r\n"), []byte("true\r"), []byte("false\n12\x00\n42"), events(4096)} {
		run(t, path, data, reference(t, data))
	}
	for _, n := range []int{4093, 4094, 4095, 4096, 4097, 65536, 1 << 20} {
		data := append([]byte{'"'}, bytes.Repeat([]byte("a"), n)...)
		data = append(data, '"', '\r', '\n', '0')
		run(t, path, data, reference(t, data))
	}
}

func TestReadFailure(t *testing.T) {
	dir, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable(t))
	cmd.Stdin = dir
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "read error\n" {
		t.Fatalf("read failure: %v, output %q", err, out)
	}
}

func BenchmarkStream(b *testing.B) {
	path := executable(b)
	data := events(16384)
	want := reference(b, data)
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for range b.N {
		run(b, path, data, want)
	}
}

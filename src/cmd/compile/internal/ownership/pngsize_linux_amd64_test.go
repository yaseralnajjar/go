// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"internal/testenv"
	"os"
	"path/filepath"
	"testing"
)

// Exercise a library that owns the concrete reader, specializes
// io.ReadFull, and returns scalar results across a package boundary.
func TestPNGSize(t *testing.T) {
	dir := setup(t)
	for _, name := range []string{"go.mod", "main.go", "header/header.go"} {
		input, err := os.ReadFile(filepath.Join("testdata/pngsize", name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, name, string(input))
	}
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewGray(image.Rect(0, 0, 319, 47))); err != nil {
		t.Fatal(err)
	}
	data := imageData.Bytes()
	const invalid = "pngsize: invalid or incomplete header\n"
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		check := func(input []byte, out, diag string) {
			t.Helper()
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(input)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			if err != nil || string(got) != out || stderr.String() != diag {
				t.Fatalf("%v input %x: got %q, %q, %v; want %q, %q", flags, input, got, stderr.String(), err, out, diag)
			}
		}
		check(data, "319 47\n", "")
		for n := range 24 {
			check(data[:n], "", invalid)
		}
		for _, off := range []int{0, 7, 11, 15} {
			buf := bytes.Clone(data[:24])
			buf[off] ^= 1
			check(buf, "", invalid)
		}
		for _, off := range []int{16, 20} {
			buf := bytes.Clone(data[:24])
			for _, v := range []uint32{0, 1 << 31, ^uint32(0)} {
				binary.BigEndian.PutUint32(buf[off:], v)
				check(buf, "", invalid)
			}
		}
		buf := bytes.Clone(data[:24])
		binary.BigEndian.PutUint32(buf[16:], 1<<31-1)
		binary.BigEndian.PutUint32(buf[20:], 1)
		check(buf, "2147483647 1\n", "")
	}
}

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

const sliceProducers = `package leaf
func Filter(src []byte) []byte {
	dst := make([]byte, 0, len(src))
	for _, c := range src {
		if c != 0 { dst = append(dst, c) }
	}
	return dst
}
func Generate(n int) []byte {
	dst := make([]byte, 0)
	for i := range n { dst = append(dst, byte(i)) }
	return dst
}
func Pick(n int) []byte {
	a := make([]byte, 0)
	b := make([]byte, 3)
	b[0] = 77
	if n == 0 { return a }
	for i := range n {
		a = append(a, byte(i))
		if i == 1 { return b }
	}
	return a
}
func Triples(n int) [][3]byte {
	var a [][3]byte
	for i := range n { a = append(a, [3]byte{byte(i), 11, 22}) }
	return a
}
`

// Exercise private reserves, partial trailing elements, private mappings,
// repeated growth in the caller and exits that drop different siblings.
func TestOwnedSliceTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceProducers)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func extend(n int) []byte {
	a := leaf.Generate(n)
	a = append(a, 42)
	return a
}
func check(n int) bool {
	a := extend(n)
	if len(a) != n+1 { return false }
	for i, b := range a {
		if i < n && b != byte(i) || i == n && b != 42 { return false }
	}
	b := leaf.Filter(a)
	clear(a)
	if len(b) != n+1-(n+255)/256 { return false }
	for _, c := range b { if c == 0 { return false } }
	c := leaf.Triples(n)
	if (c == nil) != (n == 0) { return false }
	c = append(c,[3]byte{0,11,22})
	for i, v := range c {
		if i < n && v[0] != byte(i) || v[1] != 11 || v[2] != 22 { return false }
	}
	return true
}
func main() {
	for i := range 3 {
		v := leaf.Pick(i)
		if v == nil || i < 2 && len(v) != i || i == 2 && (len(v) != 3 || v[0] != 77) { return }
	}
	leaf.Generate(19000)
	_ = leaf.Generate(1)
	if check(0) && check(1) && check(31) && check(8193) && check(19000) && check(150001) { println("pass") }
}`)
	overlay := ledgerOverlay(t)
	for _, flags := range [][]string{nil, {"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		log, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v", flags, err)
		}
		if flags == nil {
			if string(log) != "pass\n" {
				t.Fatalf("ordinary: %q", log)
			}
			continue
		}
		stats, err := readLedger(bytes.NewReader(log), "pass\n", func(generation, uint64) {})
		if err != nil || stats.acquired == 0 || stats.acquired != stats.released || stats.peakObjects > 5 {
			t.Fatalf("%v: %+v, %v", flags, stats, err)
		}
	}
}

func TestOwnedSliceTransferReject(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/f.go", sliceProducers+`
func Capacity(p []byte) []byte {
	v := make([]byte,1)
	v[0] = byte(cap(p))
	return v
}
`)
	for _, tc := range []struct{ name, decl, body string }{
		{"cap", "", "v:=leaf.Generate(4);println(cap(v))"},
		{"nested cap", "", "println(cap(leaf.Generate(4)))"},
		{"alias cap", "", "v:=leaf.Generate(4);w:=v[:];println(cap(w))"},
		{"through call", "", "v:=leaf.Generate(4);w:=leaf.Capacity(v);println(len(w))"},
		{"observe producer", "func bad()[]byte{a:=make([]byte,0);a=append(a,1);println(cap(a));return a}", ""},
		{"borrowed branch", "func bad(x []byte)[]byte{a:=make([]byte,0);if len(x)==0{return x};return a}", ""},
		{"stale interior", "func bad()[]byte{a:=make([]byte,5);b:=a[1:];a=append(a,1);return b}", ""},
		{"spare interior", "func bad()[]byte{a:=make([]byte,5,8);return a[1:7]}", ""},
		{"replace", "func bad(x []byte)[]byte{a:=make([]byte,1);a=x;return a}", ""},
		{"escape", "var sink []byte", "v:=leaf.Generate(4);sink=v"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.decl+"\nfunc main(){leaf.Generate(0);"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("ownership: %v %s", err, out)
			}
		})
	}
}

// The worker reads and writes across scheduler suspensions. Force a
// pending CR at the end of a full chunk and flush a final unpaired CR.
func TestDOS2Unix(t *testing.T) {
	dir := streamProgram(t, "dos2unix")
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		for _, input := range [][]byte{
			nil, []byte("\r"), []byte("\x00\xff\r\r\nx\r\n\r"),
			append(bytes.Repeat([]byte{'x'}, 16383), '\r', '\n', 'y', '\r'),
			bytes.Repeat([]byte{'\r'}, 16385),
			bytes.Repeat([]byte("hello\r\nworld\r"), 32769),
		} {
			cmd := testenv.Command(t, filepath.Join(dir, "app"))
			cmd.Stdin = bytes.NewReader(input)
			got, err := cmd.CombinedOutput()
			want := bytes.ReplaceAll(input, []byte("\r\n"), []byte("\n"))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%v on %d bytes: %v, got %d bytes, want %d", flags, len(input), err, len(got), len(want))
			}
		}
	}
}

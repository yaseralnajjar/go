// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command numstat totals insertions, deletions and binary files in
// the line-oriented output of git diff --numstat.
package main

import (
	"io"
	"strconv"
	"strings"
	"syscall"
)

func fields(line string) (string, string, bool) {
	first, rest, ok := strings.Cut(line, "\t")
	second, path, found := strings.Cut(rest, "\t")
	return first, second, ok && found && len(path) > 0
}

func decimal(s string) (uint64, bool) {
	var n uint64
	for i := 0; i < len(s); i++ {
		d := uint64(s[i] - '0')
		if d > 9 || n > (^uint64(0)-d)/10 {
			return 0, false
		}
		n = n*10 + d
	}
	return n, len(s) > 0
}

type totals struct {
	added, removed, binary uint64
}

func (t *totals) count(line []byte) bool {
	s := string(line)
	left, right, ok := fields(s)
	if !ok {
		return false
	}
	if left == "-" && right == "-" {
		t.binary++
		return t.binary != 0
	}
	a, good := decimal(left)
	b, valid := decimal(right)
	if !good || !valid || t.added+a < t.added || t.removed+b < t.removed {
		return false
	}
	t.added += a
	t.removed += b
	return true
}

type descriptor int

func (fd descriptor) Read(p []byte) (int, error) {
	n, err := syscall.Read(int(fd), p)
	if err != nil {
		return 0, err
	}
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func block(r io.Reader, p []byte) ([]byte, error) {
	n, err := io.ReadFull(r, p)
	if n < 0 || n > len(p) {
		return nil, io.ErrShortBuffer
	}
	return p[:n], err
}

func main() {
	var t totals
	buf := make([]byte, 8192)
	var line []byte
	for {
		data, err := block(descriptor(syscall.Stdin), buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			println("numstat: read failed")
			return
		}
		for _, b := range data {
			if b != '\n' {
				line = append(line, b)
				continue
			}
			if !t.count(line) {
				println("numstat: invalid record or overflow")
				return
			}
			line = line[:0]
		}
		if err != nil {
			break
		}
	}
	if len(line) > 0 && !t.count(line) {
		println("numstat: invalid record or overflow")
		return
	}
	out := make([]byte, 0, 64)
	out = strconv.AppendUint(out, t.added, 10)
	out = append(out, ' ')
	out = strconv.AppendUint(out, t.removed, 10)
	out = append(out, ' ')
	out = strconv.AppendUint(out, t.binary, 10)
	out = append(out, '\n')
	n, err := syscall.Write(syscall.Stdout, out)
	if err != nil || n != len(out) {
		println("numstat: write failed")
	}
}

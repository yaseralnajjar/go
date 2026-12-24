// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command logdigest reads newline-delimited JSON from stdin. It counts
// invalid records and sums xxHash64 over valid records, excluding line endings.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"strconv"
	"syscall"

	"github.com/cespare/xxhash/v2"
)

type file int

func (in file) Read(p []byte) (int, error) {
	for {
		n, e := syscall.Read(int(in), p)
		if e == syscall.EINTR {
			continue
		}
		if e != nil {
			return 0, e
		}
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}

func (out file) Write(p []byte) (int, error) {
	for {
		n, err := syscall.Write(int(out), p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n != len(p) {
			return n, io.ErrShortWrite
		}
		return n, nil
	}
}

type format struct {
	split bufio.SplitFunc
	sum   func([]byte) uint64
}

func (f *format) record(p []byte) (int, []byte, error) { return f.split(p, true) }
func (f *format) hash(p []byte) uint64                 { return f.sum(p) }

type totals struct {
	Valid, Invalid int
	Digest         uint64
}

func main() {
	r := bufio.NewReaderSize(file(0), 4096)
	f := format{split: bufio.ScanLines, sum: xxhash.Sum64}
	var t totals
	for {
		p, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			println("read error")
			return
		}
		if len(p) > 0 {
			n, record, e := f.record(p)
			if e != nil || n != len(p) {
				println("split error")
				return
			}
			if json.Valid(record) {
				t.Valid++
				t.Digest += f.hash(record)
			} else {
				t.Invalid++
			}
		}
		if err == io.EOF {
			break
		}
	}
	out := []byte("{\"Valid\":")
	out = strconv.AppendInt(out, int64(t.Valid), 10)
	out = append(out, ",\"Invalid\":"...)
	out = strconv.AppendInt(out, int64(t.Invalid), 10)
	out = append(out, ",\"Digest\":"...)
	out = strconv.AppendUint(out, t.Digest, 10)
	out = append(out, '}', '\n')
	if _, err := file(1).Write(out); err != nil {
		println("write error")
	}
}

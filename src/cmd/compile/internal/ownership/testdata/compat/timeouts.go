// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command timeouts reads newline-delimited durations and writes JSON settings.
package main

import (
	"bufio"
	"encoding/json"
	"io"
	"syscall"
	"time"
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

type setting struct {
	Timeout int64
	Valid   bool
}

func main() {
	r := bufio.NewReaderSize(file(0), 64)
	enc := json.NewEncoder(file(1))
	for {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return
		}
		if len(line) > 0 {
			if line[len(line)-1] == '\n' {
				line = line[:len(line)-1]
			}
			s := string(line)
			d, e := time.ParseDuration(s)
			if enc.Encode(setting{int64(d), e == nil}) != nil {
				return
			}
		}
		if err == io.EOF {
			return
		}
	}
}

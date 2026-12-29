// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command dos2unix replaces CRLF with LF on a stream of arbitrary bytes.
package main

import "syscall"

// Delay a trailing CR until the next read distinguishes CRLF from a
// literal CR. An empty final chunk flushes the last pending CR.
func normalize(src []byte, pending bool) []byte {
	dst := make([]byte, 0, len(src))
	for _, c := range src {
		if pending && c != '\n' {
			dst = append(dst, '\r')
		}
		pending = c == '\r'
		if !pending {
			dst = append(dst, c)
		}
	}
	if len(src) == 0 && pending {
		dst = append(dst, '\r')
	}
	return dst
}

func write(p []byte) bool {
	for len(p) > 0 {
		n, err := syscall.Write(syscall.Stdout, p)
		if err != nil || n == 0 {
			return false
		}
		p = p[n:]
	}
	return true
}

func convert(done chan<- bool) {
	buf := make([]byte, 16384)
	pending := false
	for {
		n, err := syscall.Read(syscall.Stdin, buf)
		if err != nil {
			done <- false
			return
		}
		chunk := buf[:n]
		out := normalize(chunk, pending)
		if !write(out) {
			done <- false
			return
		}
		if len(chunk) == 0 {
			done <- true
			return
		}
		pending = chunk[len(chunk)-1] == '\r'
	}
}

func main() {
	done := make(chan bool)
	go convert(done)
	if !<-done {
		println("dos2unix: conversion failed")
	}
}

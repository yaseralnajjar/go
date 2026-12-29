// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const bufferMethods = `package storage

type Buffer struct {
	Data []byte
	Count int
}

func (b *Buffer) Grow(n int) {
	if len(b.Data) < n {
		next := make([]byte, n)
		copy(next, b.Data)
		b.Data = next
	}
}

func (b *Buffer) Set(data []byte) {
	b.Data = make([]byte, len(data))
	copy(b.Data, data)
	b.Count = len(data)
}

func (b *Buffer) Write(data []byte) {
	b.Data = append(b.Data, data...)
	b.Count += len(data)
}

func (b *Buffer) Window(i, j int) []byte { return b.Data[i:j] }

func (b *Buffer) Reset() {
	b.Data = nil
	b.Count = 0
}
`

// Imported bodies and local declarations must preserve the same fields
// and caller-side loans, including a read of a previous generation.
func TestRecordBufferMethods(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"replace", `
			var b Buffer
			p := []byte("first")
			b.Set(p)
			p[0] = 'X'
			println(string(b.Data), b.Count)
			b.Set([]byte("second"))
			println(string(b.Data), b.Count)
			b.Reset()
			println(b.Data == nil, b.Count)`, "first 5\nsecond 6\ntrue 0\n"},
		{"append", `
			b := &Buffer{}
			p := []byte("go")
			for i := 0; i < 2048; i++ { b.Write(p) }
			if len(b.Data) == 4096 { println(b.Count, b.Data[0], b.Data[4095]) }`, "4096 103 111\n"},
		{"window", `
			b := Buffer{Data: []byte("window")}
			part := b.Window(1, 4)
			println(string(part))
			b.Grow(12)
			if len(b.Data) == 12 { println(b.Data[0], b.Data[11]) }`, "ind\n119 0\n"},
		{"conditional", `
			var b Buffer
			for i := 1; i < 514; i += 2 {
				b.Grow(i)
				if len(b.Data) > 0 { b.Data[0]++ }
			}
			if len(b.Data) > 0 { println(len(b.Data), b.Data[0]) }`, "513 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "storage/buffer.go", bufferMethods)
			write(t, dir, "main.go", `package main
import "example.org/check/storage"
type Buffer = storage.Buffer
func main() {`+tc.body+`}`)
			checkProfiles(t, dir, tc.want)
		})
	}
}

func TestRecordBufferMethodsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"live view", `
			b.Grow(4)
			part := b.Window(0, 2)
			b.Grow(16)
			println(string(part))`},
		{"changed counter", `
			for i := 8; i > 0; i-- {
				if i == 3 { i = -1 }
				b.SetSize(i)
				println(len(b.Data))
			}`},
		{"unbounded", `b.SetSize(n); println(len(b.Data))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "storage/buffer.go", bufferMethods+`
func (b *Buffer) SetSize(n int) { b.Data = make([]byte, n) }
`)
			write(t, dir, "main.go", `package main
import "example.org/check/storage"
func apply(n int) {
	var b storage.Buffer
	`+tc.body+`
}
func main() { apply(-1) }`)
			rejectProfiles(t, dir)
		})
	}
}

// The constructor stores a function under a defined type. Resolve it
// after projecting the receiver, before checking the borrowed result.
func TestRecordBufferCallback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "parser/parser.go", `package parser
type Split func([]byte, bool) (int, []byte, error)
type Parser struct{ split Split }
func First(p []byte, end bool) (int, []byte, error) {
	if end && len(p) > 0 { return 1, p[:1], nil }
	return 0, nil, nil
}
func New() *Parser { return &Parser{split: First} }
func (p *Parser) Read(s []byte) (int, []byte, error) { return p.split(s, true) }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/parser"
func main() {
	p := parser.New()
	b := []byte("hello")
	n, token, err := p.Read(b)
	println(n, string(token), err == nil)
	m, empty, e := p.Read(nil)
	println(m, empty == nil, e == nil)
}`)
	checkProfiles(t, dir, "1 h true\n0 true true\n")
}

func TestRecordBufferText(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Buffer struct{ Text string; Data []byte }
func (b *Buffer) Init() bool {
	n := min(len(b.Text)/2, 5)
	b.Data = make([]byte, n)
	copy(b.Data, b.Text[:n])
	return b.Data != nil
}
func (b *Buffer) Add() { b.Data = append(b.Data, b.Text...) }
func main() {
	b := Buffer{Text: "hello, world"}
	ok := b.Init()
	println(ok, string(b.Data))
	b.Add()
	println(string(b.Data))
}`)
	checkProfiles(t, dir, "true hello\nhellohello, world\n")
}

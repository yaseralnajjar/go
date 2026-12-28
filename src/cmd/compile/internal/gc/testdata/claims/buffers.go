// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Buffers checks bufio, bytes.Buffer and strings.Builder, whose results share
// storage with the buffer.
package main

import (
	"bufio"
	"bytes"
	"io"
	"strconv"
	"strings"

	"progs/live"
)

//go:noinline
func text(lines int) string {
	var b strings.Builder
	for i := range lines {
		b.WriteString("line ")
		b.WriteString(strconv.Itoa(i))
		b.WriteByte('\n')
	}
	return b.String() // shares the array of b
}

func round(i int) {
	s := text(50)
	live.Churn()
	live.Check(strings.Count(s, "\n") == 50 && strings.HasSuffix(s, "line 49\n"), "Builder")

	// A builder in an array and in the heap refers to itself.
	builders := make([]strings.Builder, 3)
	for j := range builders {
		builders[j].WriteString(strconv.Itoa(j + i))
	}
	last := builders[2].String()
	builders = nil
	live.Churn()
	live.Check(last == strconv.Itoa(i+2), "Builder in a slice")

	r := bufio.NewReaderSize(strings.NewReader(s), 16)
	n := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			live.Check(err == io.EOF, "ReadString")
			break
		}
		live.Check(line == "line "+strconv.Itoa(n)+"\n", line)
		n++
	}
	live.Check(n == 50, "number of lines")

	// The slice refers to the buffer of a reader that ends before it.
	head, err := bufio.NewReader(strings.NewReader(s)).Peek(6)
	live.Churn()
	live.Check(err == nil && string(head) == "line 0", "Peek")

	var words []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 8), 1000)
	sc.Split(bufio.ScanWords)
	for sc.Scan() {
		words = append(words, sc.Text())
	}
	sc = nil
	live.Churn()
	live.Check(len(words) == 100 && words[99] == "49", "Scanner")

	var out bytes.Buffer
	w := bufio.NewWriterSize(&out, 32)
	for _, word := range words {
		w.WriteString(word)
	}
	live.Check(w.Flush() == nil && out.Len() == 100/2*4+10+80, "Writer")
	tail := out.Bytes()[out.Len()-2:]
	out = bytes.Buffer{}
	live.Churn()
	live.Check(string(tail) == "49", "bytes of a buffer")

	pr, pw := io.Pipe()
	go func() {
		io.Copy(pw, io.LimitReader(strings.NewReader(s), 100))
		pw.Close()
	}()
	all, err := io.ReadAll(io.TeeReader(pr, &out))
	live.Churn()
	live.Check(err == nil && string(all) == s[:100] && out.String() == s[:100], "Pipe")
}

func main() { live.Main("buffers", round) }

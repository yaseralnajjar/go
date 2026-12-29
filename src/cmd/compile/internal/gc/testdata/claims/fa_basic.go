// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Cycles of objects of the standard library, which have a field that says to which other
// object they belong.
package main

import (
	"bufio"
	"container/list"
	"fmt"
	"strings"
	"sync"

	"progs/live"
)

type waiter struct {
	mu   sync.Mutex
	cond *sync.Cond
	n    int
}

func cond(int) {
	w := &waiter{}
	w.cond = sync.NewCond(&w.mu)
	done := make(chan bool)
	go func() {
		w.mu.Lock()
		for w.n == 0 {
			w.cond.Wait()
		}
		w.mu.Unlock()
		done <- true
	}()
	w.mu.Lock()
	w.n++
	w.mu.Unlock()
	w.cond.Broadcast()
	<-done
}

func lists(int) {
	l := list.New()
	for i := range 10 {
		l.PushBack(fmt.Sprint(i))
	}
	l.MoveToFront(l.Back())
	l.Remove(l.Front().Next())
	live.Check(l.Front().Value.(string) == "9" && l.Len() == 9, "list")
}

// element keeps only an element.
func element(int) {
	l := list.New()
	for i := range 10 {
		l.PushFront(i)
	}
	e := l.Back()
	l = nil
	live.Churn()
	n := 0
	for ; e != nil; e = e.Prev() {
		live.Check(e.Value.(int) == n, "element")
		n++
	}
	live.Check(n == 10, "elements")
}

// long has a list that lives on when all of its elements go, one by one.
var cache = list.New()

func long(i int) {
	for j := range 5 {
		cache.PushFront(fmt.Sprint(i, j))
	}
	for cache.Len() > 3 {
		cache.Remove(cache.Back())
	}
}

type stream struct {
	r    *bufio.Reader
	w    *bufio.Writer
	text *strings.Reader
	out  []byte
}

func (s *stream) Read(p []byte) (int, error)  { return s.text.Read(p) }
func (s *stream) Write(p []byte) (int, error) { s.out = append(s.out, p...); return len(p), nil }

func newStream(text string) *stream {
	s := &stream{text: strings.NewReader(text)}
	s.r = bufio.NewReader(s)
	s.w = bufio.NewWriter(s)
	return s
}

func buffers(int) {
	s := newStream("a b c\nd e f\n")
	for range 2 {
		line, err := s.r.ReadString('\n')
		live.Check(err == nil, "ReadString")
		s.w.WriteString(line)
	}
	s.w.Flush()
	live.Check(string(s.out) == "a b c\nd e f\n", "stream")
}

func reader(int) {
	r := newStream("one two\n").r
	live.Churn()
	line, _ := r.ReadString('\n')
	live.Check(line == "one two\n", "reader")
}

func main() {
	live.Main("cond", cond)
	live.Main("lists", lists)
	live.Main("element", element)
	live.Main("long", long)
	live.Main("buffers", buffers)
	live.Main("reader", reader)
}

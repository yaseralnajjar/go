// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_chat has servers with a map of their clients, which have a connection behind an
// interface, a context, and functions, and refer back to the server. It checks the counts, and
// that no objects stay behind.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

// known has the names of what leaves objects behind. By its type, a tap could be in more than
// two families, as a connection of the HTTP client is.
var known = []string{"hose drops with its taps"}

var failed bool

func measure(name string, n int, f func(i int)) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(10 * time.Millisecond)
		return lk_graph.Live()
	}
	for i := range 20 {
		f(i)
	}
	before := settle()
	for i := range n {
		f(i)
	}
	left := settle() - before
	mark := ""
	// A few objects can be those of the runtime, whatever n is.
	if left > 10 && 2*left >= int64(n) {
		mark = "   known"
		if !slices.Contains(known, name) {
			mark = "   FAIL"
			failed = true
		}
	}
	fmt.Printf("%-52s %7.2f objects for each round%s\n", name, float64(left)/float64(n), mark)
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

// A wire is a connection. The function is called when it is closed.
type wire struct {
	in      []byte
	out     int
	onClose func(code int)
}

func (w *wire) Read(p []byte) (int, error) {
	if len(w.in) == 0 {
		return 0, io.EOF
	}
	n := copy(p, w.in)
	w.in = w.in[n:]
	return n, nil
}

func (w *wire) Write(p []byte) (int, error) { w.out += len(p); return len(p), nil }

func (w *wire) Close() error {
	if w.onClose != nil {
		w.onClose(1000)
	}
	return nil
}

type server struct {
	name    string
	clients map[*client]bool
	byName  map[string]*client
}

type client struct {
	srv    *server
	name   string
	conn   io.ReadWriteCloser
	br     *bufio.Reader
	send   chan []byte
	ctx    context.Context
	cancel context.CancelFunc
	leave  func()
	ping   *time.Timer
	code   int
}

const (
	withReader = 1 << iota
	withContext
	withLeave
	withClose
	withPing
	all = 1<<iota - 1
)

func (s *server) connect(ctx context.Context, name string, with int) *client {
	w := &wire{in: []byte("hello " + name + "\n")}
	c := &client{srv: s, name: name, conn: w, send: make(chan []byte, 4)}
	if with&withReader != 0 {
		c.br = bufio.NewReader(w)
	}
	if with&withContext != 0 {
		c.ctx, c.cancel = context.WithCancel(ctx)
	}
	if with&withLeave != 0 {
		c.leave = func() { c.srv.remove(c) }
	}
	if with&withClose != 0 {
		w.onClose = func(code int) { c.code = code }
	}
	if with&withPing != 0 {
		c.ping = time.AfterFunc(time.Hour, func() { c.send <- nil })
	}
	s.clients[c], s.byName[name] = true, c
	return c
}

func (s *server) remove(c *client) {
	delete(s.clients, c)
	delete(s.byName, c.name)
}

// end does what a client does at its end, except to leave the server.
func (c *client) end() {
	if c.br != nil {
		line, err := c.br.ReadString('\n')
		live.Check(err == nil && line == "hello "+c.name+"\n", "line")
	}
	c.send <- []byte("bye")
	c.conn.Write(<-c.send)
	if c.cancel != nil {
		c.cancel()
	}
	if c.ping != nil {
		c.ping.Stop()
	}
	c.conn.Close()
	live.Check(c.conn.(*wire).out == 3 && c.srv.name != "", "client")
}

func newServer() *server {
	return &server{name: "s", clients: map[*client]bool{}, byName: map[string]*client{}}
}

// A tap is a client that is itself the source of its reader, as a connection of the HTTP
// client is.
type hose struct{ taps map[*tap]bool }

type tap struct {
	of   *hose
	conn io.Reader
	br   *bufio.Reader
	n    int
}

func (t *tap) Read(p []byte) (int, error) { n, err := t.conn.Read(p); t.n += n; return n, err }

func (h *hose) open() *tap {
	t := &tap{of: h, conn: &wire{in: []byte("x\n")}}
	t.br = bufio.NewReader(t)
	h.taps[t] = true
	return t
}

// A request has a context with a session that refers to it.
type request struct {
	ctx  context.Context
	path string
}

type session struct {
	req  *request
	user string
}

type sessionKey struct{}

func newRequest() *request {
	r := &request{path: "/ws"}
	r.ctx = context.WithValue(context.Background(), sessionKey{}, &session{req: r, user: "u"})
	return r
}

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	const n = 100
	names := map[int]string{0: "connection only", withReader: "reader", withContext: "context", withLeave: "function",
		withClose: "function in the connection", withPing: "timer", all: "all"}
	for _, with := range []int{0, withReader, withContext, withLeave, withClose, withPing, all} {
		what := ", " + names[with]
		measure("server drops with clients"+what, n, func(i int) {
			s := newServer()
			for _, name := range []string{"a", "b", "c"} {
				s.connect(context.Background(), name, with).end()
			}
		})
		s := newServer()
		s.connect(context.Background(), "stays", with)
		measure("client comes and goes"+what, n, func(i int) {
			c := s.connect(context.Background(), fmt.Sprint(i), with)
			c.end()
			s.remove(c)
		})
		measure("client of a request comes and goes"+what, n, func(i int) {
			r := newRequest()
			c := s.connect(r.ctx, fmt.Sprint(i), with)
			c.end()
			s.remove(c)
			live.Check(r.ctx.Value(sessionKey{}).(*session).req.path == "/ws", "request")
		})
		measure("server drops with clients of requests"+what, n, func(i int) {
			s := newServer()
			for _, name := range []string{"a", "b"} {
				s.connect(newRequest().ctx, name, with).end()
			}
		})
	}

	measure("hose drops with its taps", n, func(i int) {
		h := &hose{taps: map[*tap]bool{}}
		h.open()
		h.open()
	})
	h := &hose{taps: map[*tap]bool{}}
	h.open()
	measure("tap comes and goes", n, func(i int) {
		t := h.open()
		line, _ := t.br.ReadString('\n')
		live.Check(line == "x\n" && t.n == 2, "tap")
		delete(h.taps, t)
	})
	if failed {
		fmt.Println("FAIL: objects stay behind")
		os.Exit(1)
	}
	fmt.Println("ok")
}

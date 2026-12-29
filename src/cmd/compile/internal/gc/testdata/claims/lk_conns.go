// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_conns fails if the connections of an HTTP server leave objects behind, for any way
// in which a connection can end. It shows which objects these are, which of their fields
// refer to each other, whether anything else has a claim on them, and how many are free
// after certain fields have been cleared.
package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"
	"unsafe"

	"progs/live"
	"progs/lk_graph"
)

var (
	address  string
	last     uintptr // address of the last *http.conn
	connType reflect.Type
	server   = &http.Server{ErrorLog: log.New(io.Discard, "", 0)}
	failed   bool
)

// connState notes the address of a new connection.
func connState(nc net.Conn, state http.ConnState) {
	if state != http.StateNew {
		return
	}
	v := reflect.ValueOf(server).Elem()
	mu := (*sync.Mutex)(unsafe.Pointer(v.FieldByName("mu").UnsafeAddr()))
	mu.Lock()
	defer mu.Unlock()
	for _, c := range v.FieldByName("activeConn").MapKeys() {
		if c.Elem().FieldByName("rwc").Elem().Pointer() == reflect.ValueOf(nc).Pointer() {
			last = c.Pointer()
			connType = c.Type().Elem()
		}
	}
}

func serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/read":
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "read")
	case "/unread":
		io.WriteString(w, "unread")
	case "/panic":
		panic(http.ErrAbortHandler)
	case "/hijack", "/hijackpanic":
		c, rw, err := w.(http.Hijacker).Hijack()
		live.Check(err == nil, "Hijack")
		rw.WriteString("HTTP/1.0 200 OK\r\n\r\nhijack")
		rw.Flush()
		c.Close()
		if r.URL.Path == "/hijackpanic" {
			panic(http.ErrAbortHandler)
		}
	case "/wait":
		<-r.Context().Done() // the background read finds that the client is gone
	case "/slow":
		time.Sleep(20 * time.Millisecond)
	default:
		io.WriteString(w, "path "+r.URL.Path)
	}
}

type scenario struct {
	name    string
	request string
	hangup  bool // the client does not wait for the end of the response
	delay   time.Duration
}

const host = " HTTP/1.1\r\nHost: localhost\r\n"

var scenarios = []scenario{
	{"close", "GET /a" + host + "Connection: close\r\n\r\n", false, 0},
	{"keepalive", "GET /a" + host + "\r\n", true, 0},
	{"post", "POST /read" + host + "Connection: close\r\nContent-Length: 4\r\n\r\ntext", false, 0},
	{"post unread", "POST /unread" + host + "Connection: close\r\nContent-Length: 4\r\n\r\ntext", false, 0},
	{"chunked", "POST /read" + host + "Connection: close\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ntext\r\n0\r\n\r\n", false, 0},
	// The server waits for 500 ms before it closes the connection, and the runtime for up to
	// 100 ms until it gives up the claims of atomic pointers.
	{"chunked broken", "POST /read" + host + "Connection: close\r\nTransfer-Encoding: chunked\r\n\r\n4\r\nteZZZZ\r\n", false, 900 * time.Millisecond},
	{"expect", "POST /read" + host + "Connection: close\r\nExpect: 100-continue\r\nContent-Length: 4\r\n\r\ntext", false, 0},
	{"panic", "GET /panic" + host + "\r\n", false, 0},
	{"panic post", "POST /panic" + host + "Content-Length: 4\r\n\r\ntext", false, 0},
	{"hijack", "GET /hijack" + host + "\r\n", false, 0},
	{"hijack panic", "GET /hijackpanic" + host + "\r\n", false, 0},
	{"hijack chunked", "POST /hijack" + host + "Transfer-Encoding: chunked\r\n\r\n4\r\ntext\r\n", false, 0},
	{"timeout handler", "GET /limit/a" + host + "Connection: close\r\n\r\n", false, 0},
	{"timeout", "GET /limit/slow" + host + "Connection: close\r\n\r\n", false, 30 * time.Millisecond},
	{"client gone", "GET /wait" + host + "\r\n", true, 0},
	{"bad request", "GET /a HTTP/1.1\r\n\r\n", false, 0},
}

func connect(s scenario) {
	conn, err := net.Dial("tcp", address)
	live.Check(err == nil, "Dial")
	_, err = io.WriteString(conn, s.request)
	live.Check(err == nil, "WriteString")
	if s.hangup {
		if !strings.Contains(s.request, "/wait") {
			var b [512]byte
			conn.Read(b[:])
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	} else {
		io.Copy(io.Discard, conn)
	}
	conn.Close()
}

func settle(d time.Duration) int64 {
	time.Sleep(d + 5*time.Millisecond)
	return lk_graph.Live()
}

var cuts = [][]string{
	{},
	{"http.connReader.conn", "http.connReader.cond"},
	{"http.connReader.conn", "http.connReader.cond", "http.conn.curReq"},
	{"http.connReader.conn", "http.connReader.cond", "http.conn.curReq", "http.body.hdr", "http.expectContinueReader.resp"},
	{"http.connReader.conn", "http.connReader.cond", "http.conn.curReq", "http.body.hdr", "http.expectContinueReader.resp", "http.response.w"},
}

func analyze(s scenario) {
	const n = 20
	for range n {
		connect(s)
	}
	before := settle(s.delay)
	for range 4 { // at first, caches and pools can grow
		for range n {
			connect(s)
		}
		now := settle(s.delay)
		left := float64(now-before) / n
		before = now
		fmt.Printf("%s: %.2f objects for each connection\n", s.name, left)
		if left < 0.5 {
			return
		}
	}
	failed = true
	for i, cut := range cuts {
		last = 0
		connect(s)
		settle(s.delay)
		if !lk_graph.Alive(last) {
			fmt.Printf("  the connection is free\n")
			return
		}
		g := &lk_graph.Graph{Leaves: []string{"http.Server", "net.TCPListener"}}
		g.Add(last, connType)
		if i == 0 {
			g.Print()
			continue
		}
		slots := g.Slots(cut)
		g = nil
		fmt.Printf("  cut %v: %d fields, frees %d objects\n", cut, len(slots), lk_graph.Cut(slots))
	}
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	address = l.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/", serve)
	mux.Handle("/limit/", http.StripPrefix("/limit", http.TimeoutHandler(http.HandlerFunc(serve), 5*time.Millisecond, "timeout")))
	server.Handler = mux
	server.ConnState = connState
	go server.Serve(l)
	for _, s := range scenarios {
		analyze(s)
	}
	if failed {
		fmt.Println("FAIL")
		os.Exit(1)
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_clients shows what an HTTP client leaves behind, for each way in which a
// request and its connection can end. The server is not that of net/http. See
// lk_conns.go.
package main

import (
	"bufio"
	"container/list"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"progs/live"
	"progs/lk_graph"
)

var (
	url       string
	transport = &http.Transport{}
	client    = &http.Client{Transport: transport}
	last      uintptr // address of the *http.persistConn
	lru       uintptr // address of the *list.List of the idle connections
	response  uintptr // address of the last *http.Response
	connType  reflect.Type
)

func serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		path := ""
		length := 0
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if path == "" {
				path = strings.Fields(line)[1]
			}
			if strings.HasPrefix(line, "Content-Length: ") {
				fmt.Sscan(line[16:], &length)
			}
		}
		if _, err := r.Discard(length); err != nil {
			return
		}
		switch path {
		case "/chunked":
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ntext\r\n0\r\n\r\n")
		case "/more":
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n4\r\ntext\r\n")
		case "/silent":
		case "/hangup":
			return
		default:
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ntext")
		}
	}
}

func do(path string, read int64, end bool) {
	req, err := http.NewRequest("GET", url+path, nil)
	live.Check(err == nil, "NewRequest")
	req.Close = end
	resp, err := client.Do(req)
	live.Check(err == nil, "Do")
	response = reflect.ValueOf(resp).Pointer()
	io.CopyN(io.Discard, resp.Body, read)
	resp.Body.Close()
}

// idle makes a connection and notes its address.
func idle() {
	do("/text", 10, false)
	time.Sleep(time.Millisecond)
	v := reflect.ValueOf(transport).Elem()
	mu := (*sync.Mutex)(unsafe.Pointer(v.FieldByName("idleMu").UnsafeAddr()))
	mu.Lock()
	defer mu.Unlock()
	last = 0
	if ll := v.FieldByName("idleLRU").FieldByName("ll"); !ll.IsNil() {
		lru = ll.Pointer()
	}
	for it := v.FieldByName("idleConn").MapRange(); it.Next(); {
		if list := it.Value(); list.Len() > 0 {
			last = list.Index(0).Pointer()
			connType = list.Type().Elem().Elem()
		}
	}
}

var scenarios = []struct {
	name string
	run  func()
}{
	{"chunked, close early", func() {
		do("/more", 1, false)
		time.Sleep(60 * time.Millisecond) // the client tries to read the rest
		transport.CloseIdleConnections()
	}},
	{"cancel", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", url+"/silent", nil)
		live.Check(err == nil, "NewRequest")
		_, err = client.Do(req)
		live.Check(err != nil, "Do")
	}},
	{"idle timeout", func() {
		transport.CloseIdleConnections()
		transport.IdleConnTimeout = 2 * time.Millisecond
		idle()
		time.Sleep(10 * time.Millisecond)
		transport.IdleConnTimeout = 0
	}},
	{"idle connection closed", func() { transport.CloseIdleConnections() }},
	{"last request", func() { do("/text", 10, true) }},
	{"close early", func() { do("/text", 1, false); transport.CloseIdleConnections() }},
	{"chunked", func() { do("/chunked", 10, false); transport.CloseIdleConnections() }},
}

// listAt reports whether there still is a list with elements at p. If the list
// was free, there can be something else now.
func listAt(p uintptr) bool {
	word := func(p uintptr) uintptr { return **(**uintptr)(unsafe.Pointer(&p)) }
	if !lk_graph.Alive(p) {
		return false
	}
	e := word(p)                                                      // root.next
	return e != p && e%8 == 0 && lk_graph.Alive(e) && word(e+16) == p // Element.list
}

func settle() int64 {
	time.Sleep(5 * time.Millisecond)
	for i := 0; working() && i < 20; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	return lk_graph.Live()
}

// working reports whether there are goroutines for connections. The others are main
// and the one that accepts connections.
func working() bool { return runtime.NumGoroutine() > 2 }

var cuts = [][]string{
	{},
	{"http.persistConn.br", "http.persistConn.bw"},
	{"http.persistConn.br", "http.persistConn.bw", "http.persistConn.idleTimer"},
	{"http.persistConn.br", "http.persistConn.bw", "http.persistConn.idleTimer", "list.List.root.next", "list.List.root.prev"},
	{"http.persistConn.br", "http.persistConn.bw", "http.persistConn.idleTimer", "list.List.root.next", "list.List.root.prev", "http.body.hdr"},
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url = "http://" + l.Addr().String()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	const n = 20
	for _, s := range scenarios {
		for range n {
			idle()
			s.run()
		}
		before := settle()
		for range n {
			idle()
			s.run()
		}
		fmt.Printf("%s: %.2f objects for each connection\n", s.name, float64(settle()-before)/n)
		for i, cut := range cuts {
			idle()
			s.run()
			settle()
			if working() {
				fmt.Printf("  a connection is still in use\n")
				continue
			}
			if !lk_graph.Alive(last) {
				fmt.Printf("  the connection is free\n")
				break
			}
			g := &lk_graph.Graph{Leaves: []string{"http.Transport"}}
			g.Add(last, connType)
			if s.name == "chunked, close early" {
				g.Add(response, reflect.TypeFor[http.Response]())
			}
			if listAt(lru) {
				g.Add(lru, reflect.TypeFor[list.List]())
			}
			if i == 0 {
				g.Print()
				continue
			}
			slots := g.Slots(cut)
			g = nil
			fmt.Printf("  cut %v: %d fields, frees %d objects\n", cut, len(slots), lk_graph.Cut(slots))
		}
	}
}

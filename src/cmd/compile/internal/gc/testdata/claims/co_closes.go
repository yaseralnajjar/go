// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_closes has clients that close their HTTP/2 connections, while the server lives on. A
// connection refers to its server, but must not stay as long as that does. It checks that the
// number of objects does not grow with the number of connections.
package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "plain") })
	s := httptest.NewUnstartedServer(h)
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	c := s.Client()
	round := func(n int) int64 {
		for range n {
			for range 3 {
				resp, err := c.Get(s.URL)
				live.Check(err == nil, "Get")
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				live.Check(resp.ProtoMajor == 2, "HTTP/2")
			}
			c.CloseIdleConnections()
		}
		// A connection only closes a second after it has said that it will.
		time.Sleep(2 * time.Second)
		live.Churn()
		time.Sleep(40 * time.Millisecond)
		return lk_graph.Live()
	}
	const n = 30
	round(n)
	before := round(n)
	left := round(n) - before
	if left >= 5*n {
		// The pool with the states of responses keeps some connections, but not more each time.
		left = round(n) - before - left
	}
	fmt.Printf("%.2f objects for each connection\n", float64(left)/n)
	if _, fault := check(); fault != "" {
		fmt.Println("FAIL:", fault)
		os.Exit(1)
	}
	if left >= 5*n { // each has about 70
		fmt.Println("FAIL")
		os.Exit(1)
	}
	fmt.Println("ok")
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Connections serves HTTP requests with a connection for each. The connection of
// the server and what belongs to it refer to each other.
package main

import (
	"bufio"
	"io"
	"log"
	"net"
	"net/http"

	"progs/live"
)

var address string

func round(i int) {
	if i%10 != 0 {
		return // a connection takes longer than anything else here
	}
	conn, err := net.Dial("tcp", address)
	live.Check(err == nil, "Dial")
	_, err = io.WriteString(conn, "GET /path HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	live.Check(err == nil, "WriteString")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	live.Check(err == nil, "ReadResponse")
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	conn.Close()
	live.Churn()
	live.Check(err == nil && string(body) == "path /path", "ReadAll")
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	address = l.Addr().String()
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "path "+r.URL.Path)
	}))
	live.Open("connections", "cycles of the connection in net/http", round)
}

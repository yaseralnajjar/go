// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Lk_server has an HTTP server that gets a connection for each request. The
// client is not that of net/http, so what stays behind belongs to the server.
package main

import (
	"io"
	"log"
	"net"
	"net/http"

	"progs/live"
)

var address string

func round(i int) {
	if i%10 != 0 {
		return
	}
	conn, err := net.Dial("tcp", address)
	live.Check(err == nil, "Dial")
	_, err = io.WriteString(conn, "GET /path HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	live.Check(err == nil, "WriteString")
	data, err := io.ReadAll(conn)
	conn.Close()
	live.Churn()
	live.Check(err == nil && len(data) > 0, "ReadAll")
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
	live.Open("lk_server", "cycles of the connection in net/http", round)
}

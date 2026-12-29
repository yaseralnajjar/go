// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Hq_h2 sends requests with HTTP/2 to a server in the same process.
package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"strings"

	"progs/live"
)

func serve(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	io.WriteString(w, "text")
	if r.URL.Path == "/flush" {
		w.(http.Flusher).Flush()
		io.WriteString(w, "text")
	}
}

func check(resp *http.Response, err error, want string) {
	live.Check(err == nil, "request")
	data, err := io.ReadAll(resp.Body)
	live.Check(err == nil && string(data) == want, "body")
	resp.Body.Close()
}

func main() {
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(serve), Protocols: protocols}
	go server.Serve(l)
	address := "http://" + l.Addr().String()

	c := &http.Client{Transport: &http.Transport{Protocols: protocols}}
	live.Main("get", func(int) {
		resp, err := c.Get(address + "/a")
		check(resp, err, "text")
	})
	live.Main("post", func(int) {
		resp, err := c.Post(address+"/flush", "text/plain", strings.NewReader("text"))
		check(resp, err, "texttext")
	})
	live.Main("connection", func(i int) {
		if i%10 != 0 {
			return
		}
		tr := &http.Transport{Protocols: protocols}
		resp, err := (&http.Client{Transport: tr}).Get(address + "/a")
		check(resp, err, "text")
		tr.CloseIdleConnections()
	})
}

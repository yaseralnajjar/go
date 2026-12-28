// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_client sends HTTP requests over one connection. The server is not that of
// net/http, so what stays behind belongs to the client.
package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
	_ "unsafe"

	"progs/live"
)

var (
	url    string
	client = &http.Client{}
)

func serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if strings.TrimSpace(line) == "" {
				break
			}
		}
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\ntext")
	}
}

func round(i int) {
	if i%10 != 0 {
		return
	}
	resp, err := client.Get(url)
	live.Check(err == nil, "Get")
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	live.Churn()
	live.Check(err == nil && string(body) == "text", "ReadAll")
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	url = "http://" + l.Addr().String() + "/path"
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	for range 30 {
		round(0)
	}
	n0 := settle()
	for _, n := range []int{100, 1000} {
		for range n {
			round(0)
		}
		time.Sleep(20 * time.Millisecond)
		n1, _ := ownlive()
		n2 := settle()
		fmt.Printf("%d requests leave %d objects, %d after a grace period\n", n, n1-n0, n2-n0)
		n0 = n2
	}
	live.Main("lk_client", round)
}

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

func settle() int64 {
	for range 5 {
		time.Sleep(time.Millisecond)
		debug.FreeOSMemory()
	}
	n, _ := ownlive()
	return n
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Rs_tls has servers that stay while clients come and go, with TLS and without, by HTTP/1
// and HTTP/2. It fails if the connections or the requests leave objects.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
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

func measure(name string, f func()) (ok bool) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(60 * time.Millisecond)
		return lk_graph.Live()
	}
	const rounds = 30
	for range 10 {
		f()
	}
	before := settle()
	// The server has a pool of response writers, each of which keeps the last connection that
	// has used it. That can be one more than before, but not each time.
	for range 3 {
		for range rounds {
			f()
		}
		after := settle()
		each := float64(after-before) / rounds
		before = after
		_, fault := check()
		fmt.Printf("%s: %.2f objects for each round %s\n", name, each, fault)
		if fault != "" {
			return false
		}
		if each < 0.5 {
			return true
		}
	}
	return false
}

type key struct{}

// A session is in the context of a request to which it refers.
type session struct {
	r *http.Request
	n int
}

func handle(w http.ResponseWriter, r *http.Request) {
	s := new(session)
	s.r = r.WithContext(context.WithValue(r.Context(), key{}, s))
	respond(w, s.r)
}

func respond(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	s := r.Context().Value(key{}).(*session)
	s.n += int(n)
	fmt.Fprint(w, s.n, s.r == r)
}

func main() {
	time.AfterFunc(2*time.Minute, func() { panic("hangs") })
	// Only for the certificate.
	other := httptest.NewTLSServer(http.NotFoundHandler())
	cert := other.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(other.Certificate())
	other.Close()
	other = nil

	ok := true
	for _, secure := range []bool{false, true} {
		for _, major := range []int{1, 2} {
			p := new(http.Protocols)
			p.SetHTTP1(major == 1)
			p.SetHTTP2(major == 2 && secure)
			p.SetUnencryptedHTTP2(major == 2 && !secure)
			s := &http.Server{Handler: http.HandlerFunc(handle), Protocols: p}
			l, err := net.Listen("tcp", "127.0.0.1:0")
			live.Check(err == nil, "Listen")
			url := "http://" + l.Addr().String()
			if secure {
				url = "https://" + l.Addr().String()
				s.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}}
				go s.ServeTLS(l, "", "")
			} else {
				go s.Serve(l)
			}
			client := func() (*http.Client, *http.Transport) {
				t := &http.Transport{Protocols: p}
				if secure {
					t.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
				}
				return &http.Client{Transport: t, Timeout: time.Minute}, t
			}
			get := func(c *http.Client) {
				resp, err := c.Get(url)
				live.Check(err == nil && resp.ProtoMajor == major, "Get")
				b, err := io.ReadAll(resp.Body)
				live.Check(err == nil && string(b) == "0 true", "body")
				resp.Body.Close()
			}
			name := fmt.Sprintf("HTTP/%d, TLS %v, ", major, secure)
			for _, n := range []int{1, 5} {
				ok = measure(fmt.Sprint(name, "connection with ", n, " requests"), func() {
					c, t := client()
					for range n {
						get(c)
					}
					t.CloseIdleConnections()
				}) && ok
			}
			c, t := client()
			ok = measure(name+"request", func() { get(c) }) && ok
			t.CloseIdleConnections()
			s.Close()
		}
	}
	if !ok {
		fmt.Println("FAIL: objects stay behind")
		os.Exit(1)
	}
	fmt.Println("ok")
}

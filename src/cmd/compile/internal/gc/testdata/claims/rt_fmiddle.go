// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fmiddle checks that a request leaves no objects on an HTTP/1 connection that is kept,
// for the parts of a typical middleware one by one and together.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"time"

	"progs/live"
	"progs/lk_graph"
)

type key struct{}

type session struct {
	r     *http.Request
	w     *recorder
	user  string
	after []func()
}

type recorder struct {
	http.ResponseWriter
	s    *session
	code int
}

func (w *recorder) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }

type body struct {
	io.ReadCloser
	s *session
}

const (
	hasWriter  = 1 << iota // the session has the writer
	backWriter             // the writer has the session
	hasRequest             // the session has the request
	inContext              // the context of the request has the session
	inBody                 // the body of the request has the session
	hasAfter               // the session has a function that has the session
)

func middle(parts int, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := &session{user: "me"}
		x := &recorder{ResponseWriter: w}
		if parts&backWriter != 0 {
			x.s = s
		}
		if parts&hasWriter != 0 {
			s.w = x
		}
		if parts&inContext != 0 {
			r = r.WithContext(context.WithValue(r.Context(), key{}, s))
		}
		if parts&hasRequest != 0 {
			s.r = r
		}
		if parts&inBody != 0 {
			r.Body = &body{r.Body, s}
		}
		if parts&hasAfter != 0 {
			s.after = append(s.after, func() { s.user = "" })
			defer func() {
				for _, f := range s.after {
					f()
				}
			}()
		}
		next(x, r)
	}
}

func main() {
	time.AfterFunc(2*time.Minute, func() { panic("hangs") })
	hello := func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hello") }
	settle := func() int64 {
		live.Churn()
		time.Sleep(20 * time.Millisecond)
		return lk_graph.Live()
	}
	measure := func(name string, h http.Handler, headers bool) {
		s := httptest.NewServer(h)
		get := func() {
			r, _ := http.NewRequest("GET", s.URL+"/a", nil)
			if headers {
				r.Header.Set("User", "me")
			}
			resp, err := s.Client().Do(r)
			live.Check(err == nil, "Do")
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			live.Check(string(data) == "hello", "answer")
		}
		for range 20 {
			get()
		}
		before := settle()
		const n = 200
		for range n {
			get()
		}
		left := settle() - before
		fmt.Printf("%-44s %6.2f objects for each request\n", name, float64(left)/n)
		live.Check(left < n/2, name+": objects stay behind")
		s.Close()
	}
	measure("no middleware", http.HandlerFunc(hello), false)
	measure("header", http.HandlerFunc(hello), true)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{name}", func(w http.ResponseWriter, r *http.Request) {
		live.Check(r.PathValue("name") == "a", "name")
		hello(w, r)
	})
	measure("mux", mux, false)
	names := []string{"session>writer", "writer>session", "session>request", "context>session", "body>session", "functions"}
	for _, parts := range []int{
		0,
		hasWriter, backWriter, hasRequest, inContext, inBody, hasAfter,
		hasWriter | backWriter,
		hasRequest | inContext,
		hasRequest | inBody,
		hasRequest | inBody | inContext,
		hasRequest | inContext | hasWriter | backWriter,
		hasRequest | inContext | hasAfter,
		hasWriter | backWriter | hasAfter,
		1<<len(names) - 1,
	} {
		name := ""
		for i, s := range names {
			if parts>>i&1 != 0 {
				name += " " + s
			}
		}
		if parts == 1<<len(names)-1 {
			name = " all"
		}
		measure("middleware:"+name, middle(parts, hello), false)
	}
	fmt.Println("ok")
}

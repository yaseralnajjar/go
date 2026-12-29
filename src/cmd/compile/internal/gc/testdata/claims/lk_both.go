// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

// Lk_both has an HTTP client and a server that talk to each other, as function
// client of testdata/apps does.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
	_ "unsafe"

	"progs/live"
)

type item struct {
	Name  string
	Count int
	Price float64
}

type store struct {
	mu    sync.Mutex
	items map[string]item
}

func (s *store) put(w http.ResponseWriter, r *http.Request) {
	var it item
	if err := json.NewDecoder(r.Body).Decode(&it); err != nil {
		http.Error(w, "bad item", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.items[r.PathValue("id")] = it
	s.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
}

func (s *store) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	it, ok := s.items[r.PathValue("id")]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(it)
}

var (
	base       string
	httpClient = &http.Client{Timeout: 10 * time.Second}
)

func do(method, url string, in, out any) (status int, err error) {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return 0, err
		}
	}
	req, err := http.NewRequest(method, url, &body)
	if err != nil {
		return 0, err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if out == nil || res.StatusCode != http.StatusOK {
		_, err := io.Copy(io.Discard, res.Body) // the connection is used again
		return res.StatusCode, err
	}
	return res.StatusCode, json.NewDecoder(res.Body).Decode(out)
}

func round(i int) {
	if i%10 != 0 {
		return
	}
	id := url.PathEscape("no " + strconv.Itoa(i%70/10))
	created, err := do("PUT", base+"/items/"+id, item{"nuts", i, 150}, nil)
	live.Check(err == nil && created == http.StatusCreated, "PUT")
	var it item
	found, err := do("GET", base+"/items/"+id, nil, &it)
	live.Churn()
	live.Check(err == nil && found == http.StatusOK && it == item{"nuts", i, 150}, "GET")
	missing, err := do("GET", base+"/items/other", nil, &it)
	live.Check(err == nil && missing == http.StatusNotFound, "GET of a missing item")
}

func main() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	base = "http://" + l.Addr().String()
	s := &store{items: make(map[string]item)}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /items/{id}", s.put)
	mux.HandleFunc("GET /items/{id}", s.get)
	go http.Serve(l, mux)
	for range 30 {
		round(0)
	}
	n0 := settle()
	for _, n := range []int{100, 1000} {
		for i := range n {
			round(10 * i)
		}
		time.Sleep(20 * time.Millisecond)
		n1, _ := ownlive()
		n2 := settle()
		fmt.Printf("%d rounds leave %d objects, %d after a grace period\n", n, n1-n0, n2-n0)
		n0 = n2
	}
	live.Main("lk_both", round)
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

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// files writes some files, and finds and reads them again.
func files(w io.Writer, n int) (err error) {
	dir, err := os.MkdirTemp("", "apps")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

	for i, name := range []string{"a.txt", "sub/b.txt", "sub/deep/c.log"} {
		name = filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(name), 0o777); err != nil {
			return err
		}
		if err := os.WriteFile(name, []byte(strings.Repeat("line\n", n%5+i)), 0o666); err != nil {
			return err
		}
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		lines, err := countLines(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, filepath.ToSlash(rel), lines, filepath.Ext(path))
		return err
	})
	if err != nil {
		return err
	}
	_, err = os.ReadFile(filepath.Join(dir, "missing"))
	_, err = fmt.Fprintln(w, errors.Is(err, fs.ErrNotExist))
	return err
}

func countLines(name string) (lines int, err error) {
	f, err := os.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		lines++
	}
	return lines, s.Err()
}

// A store is what the server of the app client serves.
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

// serve starts the server the first time. It runs until the program ends.
var serve = sync.OnceValues(func() (base string, err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	s := &store{items: make(map[string]item)}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /items/{id}", s.put)
	mux.HandleFunc("GET /items/{id}", s.get)
	go http.Serve(ln, mux)
	return "http://" + ln.Addr().String(), nil
})

var httpClient = &http.Client{Timeout: 10 * time.Second}

// do sends a request. If the server is content, it decodes the answer into out.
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

// client stores an item in the server, and gets it back.
func client(w io.Writer, n int) error {
	base, err := serve()
	if err != nil {
		return err
	}
	id := url.PathEscape("no " + strconv.Itoa(n%10))
	created, err := do("PUT", base+"/items/"+id, item{"nuts", n, 150}, nil)
	if err != nil {
		return err
	}
	var it item
	found, err := do("GET", base+"/items/"+id, nil, &it)
	if err != nil {
		return err
	}
	missing, err := do("GET", base+"/items/other", nil, &it)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, created, found, it, missing)
	return err
}

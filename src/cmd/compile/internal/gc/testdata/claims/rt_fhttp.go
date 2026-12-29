// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rt_fhttp has an HTTP/1 service as programs have it: middleware that wraps the writer and
// the body, values and functions in contexts, forms, files, compression, streams, a proxy,
// connections that a handler takes over, and whole servers that start and stop. It checks
// the answers and the counts, and that no kind of request leaves objects.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type key struct{}

// A session refers to its request, and the context of the request to it.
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
	size int
}

func (w *recorder) WriteHeader(code int) { w.code = code; w.ResponseWriter.WriteHeader(code) }
func (w *recorder) Write(b []byte) (int, error) {
	w.size += len(b)
	return w.ResponseWriter.Write(b)
}
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type body struct {
	io.ReadCloser
	s *session
	n int
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += n
	return n, err
}

func withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := &session{user: r.Header.Get("User")}
		s.w = &recorder{ResponseWriter: w, s: s, code: 200}
		s.r = r.WithContext(context.WithValue(r.Context(), key{}, s))
		s.r.Body = &body{s.r.Body, s, 0}
		s.after = append(s.after, func() { s.user = "" })
		defer func() {
			for _, f := range s.after {
				f()
			}
		}()
		next.ServeHTTP(s.w, s.r)
	})
}

type zipped struct {
	http.ResponseWriter
	z *gzip.Writer
}

func (w *zipped) Write(b []byte) (int, error) { return w.z.Write(b) }

func compressed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		x := &zipped{w, gzip.NewWriter(w)}
		defer x.z.Close()
		next(x, r)
	}
}

func handler(dir string, sessions bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user/{name}", func(w http.ResponseWriter, r *http.Request) {
		user := r.Header.Get("User")
		if s, ok := r.Context().Value(key{}).(*session); ok {
			live.Check(s.r.Context().Value(key{}) == s, "session")
			user = s.user
		}
		json.NewEncoder(w).Encode(map[string]any{"user": user, "name": r.PathValue("name")})
	})
	mux.HandleFunc("POST /form", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 10); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		defer f.Close()
		data, _ := io.ReadAll(f)
		fmt.Fprint(w, h.Filename, len(data), r.FormValue("a"))
	})
	mux.HandleFunc("POST /echo", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		io.Copy(w, r.Body)
	})
	mux.HandleFunc("GET /zip", compressed(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Repeat("text ", 1000))
	}))
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		c := http.NewResponseController(w)
		c.SetWriteDeadline(time.Now().Add(time.Minute))
		lines := make(chan string)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			defer close(lines)
			for i := range 3 {
				select {
				case lines <- fmt.Sprint("line ", i, "\n"):
				case <-ctx.Done():
					return
				}
			}
		}()
		for s := range lines {
			io.WriteString(w, s)
			if c.Flush() != nil {
				return // the client is gone
			}
		}
	})
	mux.HandleFunc("GET /chat", func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		out := make(chan []byte, 2)
		var wg sync.WaitGroup
		wg.Go(func() {
			for b := range out {
				rw.Write(b)
				rw.Flush()
			}
			conn.Close()
		})
		out <- []byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: chat\r\n\r\n")
		for {
			line, err := rw.ReadBytes('\n')
			if err != nil || string(line) == "bye\n" {
				break
			}
			out <- bytes.ToUpper(line)
		}
		close(out)
		wg.Wait()
	})
	mux.Handle("GET /files/", http.StripPrefix("/files/", http.FileServer(http.Dir(dir))))
	if !sessions {
		return mux
	}
	return withSession(mux)
}

func get(c *http.Client, r *http.Request) (string, http.Header) {
	r.Header.Set("User", "me")
	resp, err := c.Do(r)
	live.Check(err == nil, "Do")
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	live.Check(err == nil && resp.StatusCode < 400, "status "+resp.Status)
	return string(data), resp.Header
}

func request(method, address string, body io.Reader) *http.Request {
	r, err := http.NewRequest(method, address, body)
	live.Check(err == nil, "NewRequest")
	return r
}

func form(address string) *http.Request {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	m.WriteField("a", "x")
	w, _ := m.CreateFormFile("file", "name")
	w.Write(bytes.Repeat([]byte("0123456789"), 500))
	m.Close()
	r := request("POST", address+"/form", &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return r
}

func chat(address string) {
	conn, err := net.Dial("tcp", strings.TrimPrefix(address, "http://"))
	live.Check(err == nil, "Dial")
	defer conn.Close()
	fmt.Fprintf(conn, "GET /chat HTTP/1.1\r\nHost: a\r\nConnection: Upgrade\r\nUpgrade: chat\r\n\r\n")
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	live.Check(err == nil && resp.StatusCode == 101, "chat")
	fmt.Fprintf(conn, "hello\n")
	line, _ := r.ReadString('\n')
	live.Check(line == "HELLO\n", "line of the chat")
	fmt.Fprintf(conn, "bye\n")
	io.Copy(io.Discard, r)
}

func measure(name string, n int, f func()) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(30 * time.Millisecond)
		return lk_graph.Live()
	}
	for range 20 {
		f()
	}
	before := settle()
	for range n {
		f()
	}
	left := settle() - before
	fmt.Printf("%-28s %6.2f objects for each round\n", name, float64(left)/float64(n))
	live.Check(left < int64(n)/2, name+": objects stay behind")
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

func main() {
	log.SetOutput(io.Discard)
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	dir, err := os.MkdirTemp("", "")
	live.Check(err == nil, "MkdirTemp")
	defer os.RemoveAll(dir)
	os.WriteFile(dir+"/a.txt", bytes.Repeat([]byte("0123456789"), 1000), 0o666)

	for _, sessions := range []bool{false, true} {
		fmt.Println("with sessions:", sessions)
		test(dir, sessions)
	}
	fmt.Println("ok")
}

func test(dir string, sessions bool) {
	server := httptest.NewServer(handler(dir, sessions))
	target, _ := url.Parse(server.URL)
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	for _, keep := range []bool{true, false} {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: !keep}}
		title := func(s string) string {
			if keep {
				return s
			}
			return s + ", new connection"
		}
		for _, address := range []string{server.URL, proxy.URL} {
			title := title
			if address == proxy.URL {
				title = func(s string) string { return "proxy: " + s }
				if !keep {
					title = func(s string) string { return "proxy: " + s + ", new" }
				}
			}
			measure(title("user"), 200, func() {
				s, _ := get(client, request("GET", address+"/user/you", nil))
				live.Check(s == `{"name":"you","user":"me"}`+"\n", "user")
			})
			measure(title("form"), 100, func() {
				s, _ := get(client, form(address))
				live.Check(s == "name5000x", "form")
			})
			measure(title("echo"), 200, func() {
				s, _ := get(client, request("POST", address+"/echo", io.LimitReader(strings.NewReader("some text"), 100)))
				live.Check(s == "some text", "echo")
			})
			measure(title("zip"), 50, func() {
				s, _ := get(client, request("GET", address+"/zip", nil))
				live.Check(len(s) == 5000, "zip")
			})
			measure(title("stream"), 100, func() {
				s, _ := get(client, request("GET", address+"/stream", nil))
				live.Check(s == "line 0\nline 1\nline 2\n", "stream")
			})
			measure(title("file"), 100, func() {
				r := request("GET", address+"/files/a.txt", nil)
				r.Header.Set("Range", "bytes=5-14")
				s, _ := get(client, r)
				live.Check(s == "5678901234", "file")
			})
		}
		client.CloseIdleConnections()
	}
	measure("chat", 100, func() { chat(server.URL) })
	measure("canceled", 100, func() {
		ctx, cancel := context.WithCancel(context.Background())
		r := request("GET", server.URL+"/stream", nil).WithContext(ctx)
		resp, err := http.DefaultClient.Do(r)
		live.Check(err == nil, "Do")
		resp.Body.Read(make([]byte, 3))
		cancel()
		resp.Body.Close()
	})
	measure("server", 50, func() {
		s := httptest.NewServer(handler(dir, sessions))
		get(s.Client(), request("GET", s.URL+"/user/a", nil))
		s.Close()
	})
	shutdown := func(function, connContext, baseContext bool) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		live.Check(err == nil, "Listen")
		s := &http.Server{Handler: handler(dir, sessions)}
		if function {
			s.RegisterOnShutdown(func() { s.Handler = nil })
		}
		if connContext {
			s.ConnContext = func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, "conn", c) }
		}
		if baseContext {
			s.BaseContext = func(net.Listener) context.Context { return context.WithValue(context.Background(), "server", s) }
		}
		done := make(chan error)
		go func() { done <- s.Serve(l) }()
		c := &http.Client{Transport: &http.Transport{}}
		get(c, request("GET", "http://"+l.Addr().String()+"/user/a", nil))
		c.CloseIdleConnections()
		live.Check(s.Shutdown(context.Background()) == nil, "Shutdown")
		<-done
	}
	measure("shutdown", 50, func() { shutdown(false, false, false) })
	measure("shutdown, function", 50, func() { shutdown(true, false, false) })
	measure("shutdown, ConnContext", 50, func() { shutdown(false, true, false) })
	measure("shutdown, BaseContext", 50, func() { shutdown(false, false, true) })
	measure("shutdown, all", 50, func() { shutdown(true, true, true) })
	proxy.Close()
	server.Close()
}

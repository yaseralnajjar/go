// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Rs_http has HTTP services with what rt_fhttp leaves out: events, long polling, timeouts,
// HTTP/2 with several streams and timeouts of all kinds, functions of contexts, limits for
// each client, and handlers that panic. It checks that no objects stay behind.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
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

// A session is as those that middleware has.
type session struct {
	r     *http.Request
	w     http.ResponseWriter
	log   []string
	timer *time.Timer
	after []func()
}

type writer struct {
	http.ResponseWriter
	s    *session
	code int
}

func (w *writer) WriteHeader(code int)        { w.code = code; w.ResponseWriter.WriteHeader(code) }
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *writer) Flush()                      { w.ResponseWriter.(http.Flusher).Flush() }

func (s *session) slow() { s.log = append(s.log, "slow") }

func withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := &session{}
		s.w = &writer{w, s, 200}
		s.r = r.WithContext(context.WithValue(r.Context(), key{}, s))
		s.timer = time.AfterFunc(time.Hour, s.slow)
		defer s.timer.Stop()
		s.after = append(s.after, func() { s.log = nil })
		defer func() {
			for _, f := range s.after {
				f()
			}
		}()
		next.ServeHTTP(s.w, s.r)
	})
}

// recovers answers for handlers that panic.
func recovers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				http.Error(w, fmt.Sprint(v), 500)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// A broker sends events to those that listen.
type broker struct {
	mu   sync.Mutex
	subs map[*listener]bool
	seen map[string]*visitor
}

type listener struct {
	b      *broker
	events chan string
	r      *http.Request
	stop   func() bool
}

type visitor struct {
	b     *broker
	name  string
	n     int
	timer *time.Timer
}

func (b *broker) listen(r *http.Request) *listener {
	l := &listener{b: b, events: make(chan string, 4), r: r}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[l] = true
	l.stop = context.AfterFunc(r.Context(), l.leave)
	return l
}

func (l *listener) leave() {
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	if l.b.subs[l] {
		delete(l.b.subs, l)
		close(l.events)
	}
}

func (b *broker) publish(s string) (n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for l := range b.subs {
		select {
		case l.events <- s:
			n++
		default:
		}
	}
	return n
}

func (b *broker) visit(name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := b.seen[name]
	if v == nil {
		v = &visitor{b: b, name: name}
		v.timer = time.AfterFunc(time.Millisecond, v.forget)
		b.seen[name] = v
	}
	v.n++
	return v.n < 100
}

func (v *visitor) forget() {
	v.b.mu.Lock()
	defer v.b.mu.Unlock()
	delete(v.b.seen, v.name)
}

func handler(b *broker) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /plain", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "plain") })
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		l := b.listen(r)
		defer l.leave()
		c := http.NewResponseController(w)
		c.Flush()
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case e, ok := <-l.events:
				if !ok {
					return
				}
				fmt.Fprintf(w, "data: %s\n\n", e)
				c.Flush()
			case <-tick.C:
				return
			}
		}
	})
	mux.HandleFunc("GET /poll", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Millisecond)
		defer cancel()
		l := b.listen(r.WithContext(ctx))
		defer l.leave()
		select {
		case e := <-l.events:
			io.WriteString(w, e)
		case <-ctx.Done():
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) { panic(errors.New("panic")) })
	mux.HandleFunc("GET /abort", func(w http.ResponseWriter, r *http.Request) {
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	mux.HandleFunc("GET /limited", func(w http.ResponseWriter, r *http.Request) {
		live.Check(b.visit(r.URL.Query().Get("name")), "visit")
		io.WriteString(w, "ok")
	})
	mux.HandleFunc("GET /after", func(w http.ResponseWriter, r *http.Request) {
		done := make(chan bool)
		ctx, cancel := context.WithCancelCause(r.Context())
		s, _ := r.Context().Value(key{}).(*session)
		context.AfterFunc(ctx, func() { close(done) })
		stop := context.AfterFunc(ctx, func() {
			if s != nil {
				s.log = nil
			}
		})
		stop()
		cancel(errors.New("cause"))
		<-done
		io.WriteString(w, context.Cause(ctx).Error())
	})
	mux.HandleFunc("GET /deadline", func(w http.ResponseWriter, r *http.Request) {
		c := http.NewResponseController(w)
		d := time.Hour
		if r.ProtoMajor == 2 {
			// The connection can set a deadline after the stream has been closed. Then its
			// timer keeps the stream until it fires, as in ordinary Go.
			d = 2 * time.Second
		}
		c.SetReadDeadline(time.Now().Add(d))
		c.SetWriteDeadline(time.Now().Add(d))
		io.WriteString(w, "ok")
	})
	mux.HandleFunc("POST /json", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1000)).Decode(&m); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		m["self"] = r.Method
		json.NewEncoder(w).Encode(m)
	})
	mux.Handle("GET /timeout", http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			<-r.Context().Done()
			return
		}
		io.WriteString(w, "in time")
	}), 25*time.Millisecond, "late"))
	return mux
}

func do(c *http.Client, method, url string, body io.Reader) (int, string) {
	r, err := http.NewRequest(method, url, body)
	live.Check(err == nil, "NewRequest")
	resp, err := c.Do(r)
	if err != nil {
		return 0, err.Error()
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(b)
}

// known has the names of what still leaves objects behind with HTTP/2. This is an open fault:
// each server leaves about 6 objects.
var known = []string{"server that ends"}

var (
	mode   string // the kind of service that is measured now
	failed []string
)

func measure(name string, n int, f func(i int)) {
	settle := func() int64 {
		live.Churn()
		time.Sleep(40 * time.Millisecond)
		return lk_graph.Live()
	}
	for i := range 20 {
		f(i)
	}
	round := func() int64 {
		before := settle()
		for i := range n {
			f(i)
		}
		left := settle() - before
		for try := 0; try < 6 && left > int64(n)/2; try++ {
			// An HTTP/2 connection only closes a second after it has said that it will.
			time.Sleep(500 * time.Millisecond)
			left = settle() - before
		}
		return left
	}
	left := round()
	if left > int64(n)/2 {
		// A map or a pool can grow, but not each time.
		fmt.Printf("%-50s %7.2f objects for each round, again:\n", name, float64(left)/float64(n))
		left = round()
	}
	mark := ""
	if left > int64(n)/2 {
		mark = "   known"
		if !strings.HasPrefix(mode, "HTTP/2 true") || !slices.Contains(known, name) {
			mark = "   FAIL"
			failed = append(failed, fmt.Sprintf("%s: %s: %.2f", mode, name, float64(left)/float64(n)))
		}
	}
	fmt.Printf("%-50s %7.2f objects for each round%s\n", name, float64(left)/float64(n), mark)
	if _, fault := check(); fault != "" {
		fmt.Printf("FAIL: %s: %s\n", name, fault)
		os.Exit(1)
	}
}

func start(h http.Handler, two, timeouts bool) *httptest.Server {
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	if timeouts {
		s.Config.ReadTimeout = time.Hour
		s.Config.ReadHeaderTimeout = time.Hour
		s.Config.WriteTimeout = time.Hour
		s.Config.IdleTimeout = time.Hour
	}
	if two {
		s.EnableHTTP2 = true
		s.StartTLS()
	} else {
		s.Start()
	}
	return s
}

func test(two, sessions, timeouts bool) {
	b := &broker{subs: map[*listener]bool{}, seen: map[string]*visitor{}}
	h := handler(b)
	if sessions {
		h = withSession(h)
	}
	s := start(recovers(h), two, timeouts)
	defer s.Close()
	c := s.Client()
	if timeouts {
		t := c.Transport.(*http.Transport)
		t.IdleConnTimeout, t.ResponseHeaderTimeout = time.Hour, time.Hour
		c.Timeout = time.Hour
	}
	const n = 150
	expect := func(path string, code int, text string) func(int) {
		return func(i int) {
			got, body := do(c, "GET", strings.ReplaceAll(s.URL+path, "%", fmt.Sprint(i)), nil)
			live.Check(got == code && strings.HasPrefix(body, text), fmt.Sprint(path, ": ", got, " ", body))
		}
	}
	measure("plain", n, expect("/plain", 200, "plain"))
	measure("long poll", n, expect("/poll", 204, ""))
	measure("panic", n, expect("/panic", 500, "panic"))
	measure("abort", n, func(int) { do(c, "GET", s.URL+"/abort", nil) })
	measure("limit", n, expect("/limited?name=%", 200, "ok"))
	measure("functions of a context", n, expect("/after", 200, "cause"))
	measure("deadlines", n, expect("/deadline", 200, "ok"))
	measure("in time", n, expect("/timeout", 200, "in time"))
	measure("late", n, expect("/timeout?late", 503, "late"))
	measure("JSON", n, func(int) {
		code, body := do(c, "POST", s.URL+"/json", strings.NewReader(`{"a":[1,{"b":null}]}`))
		live.Check(code == 200 && body == `{"a":[1,{"b":null}],"self":"POST"}`+"\n", "JSON")
	})
	measure("events", 100, func(int) {
		ctx, cancel := context.WithCancel(context.Background())
		r, _ := http.NewRequestWithContext(ctx, "GET", s.URL+"/events", nil)
		resp, err := c.Do(r)
		live.Check(err == nil, "events")
		for b.publish("x") == 0 {
			time.Sleep(10 * time.Microsecond)
		}
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		live.Check(line == "data: x\n", "event")
		cancel()
		resp.Body.Close()
		for b.publish("y") != 0 {
			time.Sleep(10 * time.Microsecond)
		}
	})
	measure("several at once", 50, func(int) {
		var wg sync.WaitGroup
		for k := range 5 {
			wg.Go(func() {
				code, _ := do(c, "GET", s.URL+[]string{"/plain", "/poll", "/timeout", "/after", "/deadline"}[k], nil)
				live.Check(code == 200 || code == 204 || code == 503, "code")
			})
		}
		wg.Wait()
	})
	measure("new connection, three requests", 50, func(i int) {
		for range 3 {
			expect("/plain", 200, "plain")(i)
		}
		c.CloseIdleConnections()
	})
	measure("client that goes away", 50, func(i int) {
		r, _ := http.NewRequest("GET", s.URL+"/events", nil)
		resp, err := c.Do(r)
		live.Check(err == nil, "events")
		resp.Body.Close()
		for b.publish("y") != 0 {
			time.Sleep(10 * time.Microsecond)
		}
	})
	measure("server that ends", 30, func(int) {
		b := &broker{subs: map[*listener]bool{}, seen: map[string]*visitor{}}
		h := handler(b)
		if sessions {
			h = withSession(h)
		}
		s := start(h, two, timeouts)
		do(s.Client(), "GET", s.URL+"/plain", nil)
		do(s.Client(), "GET", s.URL+"/after", nil)
		s.Close()
	})
	measure("restart with the same listener", 30, func(int) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		live.Check(err == nil, "Listen")
		var next *http.Server
		done := make(chan error, 2)
		first := &http.Server{Handler: h}
		first.RegisterOnShutdown(func() { next.ErrorLog = first.ErrorLog })
		next = &http.Server{Handler: h, BaseContext: func(net.Listener) context.Context {
			return context.WithValue(context.Background(), key{}, first.Addr)
		}}
		go func() { done <- first.Serve(noClose{l}) }()
		c := &http.Client{Transport: &http.Transport{}}
		do(c, "GET", "http://"+l.Addr().String()+"/plain", nil)
		c.CloseIdleConnections()
		live.Check(first.Shutdown(context.Background()) == nil, "Shutdown")
		<-done
		l.(*net.TCPListener).SetDeadline(time.Time{})
		go func() { done <- next.Serve(l) }()
		do(c, "GET", "http://"+l.Addr().String()+"/plain", nil)
		c.CloseIdleConnections()
		next.Shutdown(context.Background())
		<-done
	})
}

// noClose lets a listener live on. Serve returns because its server is shut down.
type noClose struct{ net.Listener }

func (l noClose) Close() error {
	return l.Listener.(*net.TCPListener).SetDeadline(time.Now())
}

func main() {
	log.SetOutput(io.Discard)
	time.AfterFunc(5*time.Minute, func() { panic("hangs") })
	for _, two := range []bool{false, true} {
		for _, sessions := range []bool{false, true} {
			for _, timeouts := range []bool{false, true} {
				mode = fmt.Sprintf("HTTP/2 %v, sessions %v, timeouts %v", two, sessions, timeouts)
				if len(os.Args) > 1 && !strings.Contains(mode, os.Args[1]) {
					continue
				}
				fmt.Println(mode)
				test(two, sessions, timeouts)
			}
		}
	}
	if len(failed) > 0 {
		log.SetOutput(os.Stderr) // which comes first if there is much output
		log.Fatalf("objects stay behind:\n%s", strings.Join(failed, "\n"))
	}
	fmt.Println("ok")
}

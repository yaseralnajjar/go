// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Co_poll has requests that wait for an event, as in a service with long polling. Each has a
// listener that the broker knows, and a function of its context takes the listener off. So a
// listener could belong to the broker as well as to the ring with its request and context. It
// checks that all of them are freed when the request ends, since the broker stays.
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
	_ "unsafe" // for linkname

	"progs/live"
	"progs/lk_graph"
)

//go:linkname check runtime.ownfamilycheck
func check() (alive int, fault string)

type broker struct {
	mu   sync.Mutex
	subs map[*listener]bool
}

type request struct {
	ctx  context.Context
	body *body
}

// A stream is as those of HTTP/2. It forms a ring with the body of its request, and another one
// with a function, so its family is there before the listener.
type stream struct {
	ctx     context.Context
	body    *body
	timeout func()
	late    bool
}

type body struct {
	st  *stream
	buf []byte
}

func (st *stream) onTimeout() { st.late = true }

type listener struct {
	b      *broker
	events chan string
	r      *request
	stop   func() bool
}

func (b *broker) listen(r *request, late bool) *listener {
	l := &listener{b: b, events: make(chan string, 4)}
	if !late {
		l = &listener{b: b, events: make(chan string, 4), r: r}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subs[l] = true
	l.stop = context.AfterFunc(r.ctx, l.leave)
	l.r = r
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

// What a request has.
const (
	outer   = 1 << iota // a context that ends with it, in that of the server
	cancels             // one more, for the listener
	timeout             // the same with a timeout, which ends it
	stops               // the listener stops its function
	late                // the listener gets the request after its birth
	crowd               // there are other listeners
	streams             // it belongs to a stream
	all     = 1<<iota - 1
)

func names(with int) (s string) {
	for i, name := range []string{"outer", "cancels", "timeout", "stops", "late", "crowd", "streams"} {
		if with>>i&1 != 0 {
			s += " " + name
		}
	}
	return s
}

func serve(b *broker, server context.Context, with int) {
	ctx := server
	if with&outer != 0 {
		var cancel func()
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
	}
	r := &request{ctx: ctx}
	if with&streams != 0 {
		st := &stream{ctx: ctx}
		st.timeout = st.onTimeout
		st.body = &body{st: st}
		r.body = st.body
	}
	if with&(cancels|timeout) != 0 {
		var cancel func()
		if with&timeout != 0 {
			ctx, cancel = context.WithTimeout(ctx, 100*time.Microsecond)
		} else {
			ctx, cancel = context.WithCancel(ctx)
		}
		defer cancel()
		r2 := new(request)
		*r2 = *r
		r2.ctx = ctx
		r = r2
	}
	l := b.listen(r, with&late != 0)
	defer l.leave()
	if with&timeout != 0 {
		<-r.ctx.Done()
	}
	if with&stops != 0 {
		l.stop()
	}
}

func main() {
	time.AfterFunc(4*time.Minute, func() { panic("hangs") })
	server, cancel := context.WithCancel(context.Background())
	defer cancel()
	settle := func() int64 {
		live.Churn()
		time.Sleep(10 * time.Millisecond)
		return lk_graph.Live()
	}
	failed := false
	for with := range all + 1 {
		switch {
		case with&cancels != 0 && with&timeout != 0:
			continue
		case with&(outer|cancels|timeout|stops) == 0:
			continue // the context of the server keeps the function, and so the listener
		}
		b := &broker{subs: map[*listener]bool{}}
		if with&crowd != 0 {
			for range 100 {
				b.listen(&request{ctx: server}, false)
			}
		}
		for range 20 {
			serve(b, server, with)
		}
		const n = 60
		before := settle()
		for range n {
			serve(b, server, with)
		}
		left := settle() - before
		mark := ""
		if left >= n/2 {
			mark = "   FAIL"
			failed = true
		}
		fmt.Printf("%6.2f objects for each request with%s%s\n", float64(left)/n, names(with), mark)
		if _, fault := check(); fault != "" {
			fmt.Println("FAIL:", fault)
			failed = true
		}
		runtime.KeepAlive(b)
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("ok")
}

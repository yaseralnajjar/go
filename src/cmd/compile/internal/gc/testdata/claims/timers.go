// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Timers checks timers and contexts, which keep functions and arguments in the
// runtime.
package main

import (
	"context"
	"errors"
	"time"

	"progs/live"
)

type item struct{ v int }

type keyType struct{}

//go:noinline
func newItem(v int) *item { return &item{v} }

//go:noinline
func after(v int) chan *item {
	c := make(chan *item, 1)
	p := newItem(v)
	time.AfterFunc(10*time.Microsecond, func() { c <- p })
	return c
}

func round(i int) {
	c := after(i)
	live.Churn()
	p := <-c
	live.Churn()
	live.Check(p.v == i, "AfterFunc")

	// The function of a timer that never fires.
	q := newItem(i)
	t := time.AfterFunc(time.Hour, func() { q.v = -1 })
	live.Check(t.Stop() && !t.Stop() && q.v == i, "Stop")

	t = time.NewTimer(time.Hour)
	t.Reset(time.Microsecond)
	tc := t.C
	t = nil
	live.Churn()
	live.Check(!(<-tc).IsZero(), "channel of a timer")

	tick := time.NewTicker(20 * time.Microsecond)
	<-tick.C
	<-tick.C
	tick.Stop()
	<-time.After(time.Microsecond)

	// A context and its parent refer to each other until cancel.
	ctx := context.WithValue(context.Background(), keyType{}, newItem(i))
	ctx, cancel := context.WithCancel(ctx)
	child, cancelChild := context.WithTimeout(ctx, time.Hour)
	stop := context.AfterFunc(child, func() { live.Check(false, "stopped function") })
	live.Churn()
	live.Check(child.Value(keyType{}).(*item).v == i && child.Err() == nil, "value of a context")
	live.Check(stop(), "stop")
	cancel()
	<-child.Done()
	live.Check(errors.Is(child.Err(), context.Canceled), "canceled")
	cancelChild()

	short, cancelShort := context.WithTimeout(context.Background(), 10*time.Microsecond)
	<-short.Done()
	live.Check(errors.Is(short.Err(), context.DeadlineExceeded), "deadline")
	cancelShort()
}

func main() { live.Main("timers", round) }

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"
)

type result struct {
	job   int
	value string
}

// workers has a fixed number of goroutines do many jobs.
func workers(w io.Writer, n int) error {
	jobs, results := make(chan int), make(chan result)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				results <- result{job, strconv.Itoa(job * job)}
			}
		}()
	}
	go func() {
		for i := range 20 {
			jobs <- n + i
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	var all []result
	for r := range results {
		all = append(all, r)
	}
	slices.SortFunc(all, func(a, b result) int { return a.job - b.job })
	_, err := fmt.Fprintln(w, len(all), all[0], all[len(all)-1])
	return err
}

// A taskGroup runs functions, and cancels the others when one fails.
type taskGroup struct {
	wg     sync.WaitGroup
	once   sync.Once
	cancel context.CancelFunc
	err    error
}

func newGroup(ctx context.Context) (*taskGroup, context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	return &taskGroup{cancel: cancel}, ctx
}

func (g *taskGroup) run(f func() error) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		if err := f(); err != nil {
			g.once.Do(func() {
				g.err = err
				g.cancel()
			})
		}
	}()
}

func (g *taskGroup) wait() error {
	g.wg.Wait()
	g.cancel()
	return g.err
}

func group(w io.Writer, n int) error {
	g, ctx := newGroup(context.Background())
	squares := make([]int, 5)
	for i := range squares {
		g.run(func() error {
			squares[i] = (n + i) * (n + i)
			return ctx.Err()
		})
	}
	if err := g.wait(); err != nil {
		return err
	}
	fmt.Fprintln(w, squares)

	g, ctx = newGroup(context.Background())
	for range 3 {
		g.run(func() error {
			<-ctx.Done() // until the other function fails
			return nil
		})
	}
	g.run(func() error { return fmt.Errorf("step %d failed", n) })
	_, err := fmt.Fprintln(w, g.wait())
	return err
}

type userKey struct{}

// generate sends numbers until its context is done.
func generate(ctx context.Context) <-chan int {
	c := make(chan int)
	go func() {
		defer close(c)
		for i := 0; ; i++ {
			select {
			case c <- i:
			case <-ctx.Done():
				return
			}
		}
	}()
	return c
}

func cancel(w io.Writer, n int) error {
	ctx, stop := context.WithCancelCause(context.WithValue(context.Background(), userKey{}, "user"+strconv.Itoa(n)))
	sum := 0
	numbers := generate(ctx)
	for x := range numbers {
		if sum += x; x == 10 {
			break
		}
	}
	stop(errors.New("enough"))
	for range numbers { // until the goroutine has ended
	}
	_, err := fmt.Fprintln(w, ctx.Value(userKey{}), sum, ctx.Err(), context.Cause(ctx))
	return err
}

// timeout gives up on work that takes too long.
func timeout(w io.Writer, n int) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	answer := make(chan string, 1)
	timer := time.AfterFunc(time.Hour, func() { answer <- "too late" })
	defer timer.Stop()
	select {
	case s := <-answer:
		return errors.New(s)
	case <-ctx.Done():
	}

	ticker := time.NewTicker(100 * time.Microsecond)
	defer ticker.Stop()
	for range 2 {
		<-ticker.C
	}
	_, err := fmt.Fprintln(w, n, ctx.Err(), errors.Is(ctx.Err(), context.DeadlineExceeded))
	return err
}
